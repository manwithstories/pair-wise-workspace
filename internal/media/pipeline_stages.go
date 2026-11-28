package media

import (
	"context"
	"time"
)

// PlannedSource bundles one source's demuxed metadata, adjudicated
// normalization, digest and planned segments.
type PlannedSource struct {
	src    SourceInput
	digest SourceDigest
	norm   Normalization
	tm     TrackMeta
	segs   []PlannedSegment
}

// analyzeSegmentSilence derives deterministic per-frame amplitude peaks from
// the segment payload and returns the first qualifying silent span. The
// mapping from bytes to peaks is fixed, so identical payloads always yield
// identical silence results. An empty payload produces no span.
func analyzeSegmentSilence(item QueueItem, cfg SilenceConfig) *SilenceSpan {
	if len(item.Payload) == 0 {
		return nil
	}
	const frameStepUs int64 = 100_000 // 10 ms analysis frames
	span := item.Segment.Range.EndUs - item.Segment.Range.StartUs
	nFrames := int(span / frameStepUs)
	if nFrames <= 0 {
		return nil
	}
	peaks := make([]float64, nFrames)
	for i := 0; i < nFrames; i++ {
		// Fold payload bytes into a stable normalized amplitude per frame.
		b := item.Payload[i%len(item.Payload)]
		peaks[i] = float64(b) / 255.0
	}
	block := AudioBlock{StartUs: item.Segment.Range.StartUs, FrameStep: frameStepUs, Peaks: peaks}
	spans, err := DetectSilence([]AudioBlock{block}, cfg)
	if err != nil || len(spans) == 0 {
		return nil
	}
	return &spans[0]
}

// planSource demuxes one source, normalizes its tracks and plans segments.
func (p *Pipeline) planSource(ctx context.Context, src SourceInput) (PlannedSource, error) {
	probe, err := ProbeBytes(src.Path, src.Data, src.Declared)
	if err != nil {
		return PlannedSource{}, err
	}
	// Use the first video track as the presentation track; audio-only
	// sources fall back to the first track.
	idx := 0
	for i, tr := range probe.Tracks {
		if tr.MediaType == "video" {
			idx = i
			break
		}
	}
	tm := probe.Tracks[idx]
	norm, err := NormalizeTrack(tm, DefaultNormalizeConfig())
	if err != nil {
		return PlannedSource{}, err
	}
	normKey, err := NormalizationKey(*norm)
	if err != nil {
		return PlannedSource{}, err
	}
	digest := SourceDigest{
		Path:             src.Path,
		SHA256:           CanonicalSourceDigest(src.Path, src.Data, src.Declared),
		Size:             int64(len(src.Data)),
		NormalizationKey: normKey,
	}
	segs, err := PlanSegments(src.Path, tm, norm, p.cfg.Segment)
	if err != nil {
		return PlannedSource{}, err
	}
	return PlannedSource{src: src, digest: digest, norm: *norm, tm: tm, segs: segs}, nil
}

// enqueueAll pushes every planned segment into the bounded queue. The
// payload is a deterministic per-segment byte slice derived from the coded
// packets intersecting the segment's time range, so memory accounting and
// fingerprints both reflect real segment content.
func (p *Pipeline) enqueueAll(ctx context.Context, plans []PlannedSource) {
	defer p.queue.Close()
	for _, pl := range plans {
		for _, seg := range pl.segs {
			payload := p.segmentPayload(pl, seg)
			item := QueueItem{
				Source:     seg.Source,
				TrackIndex: seg.TrackIndex,
				Segment:    seg,
				Payload:    payload,
			}
			if err := p.queue.Enqueue(ctx, item); err != nil {
				// Cancellation: stop enqueuing; committed work stays intact.
				return
			}
		}
	}
}

// segmentPayload gathers coded packet bytes whose microsecond range
// intersects the segment, using exact rational conversion.
func (p *Pipeline) segmentPayload(pl PlannedSource, seg PlannedSegment) []byte {
	probe, err := ProbeBytes(pl.src.Path, pl.src.Data, pl.src.Declared)
	if err != nil {
		return nil
	}
	var buf []byte
	for _, pkt := range probe.Packets {
		if pkt.StreamIndex != seg.TrackIndex {
			continue
		}
		start, end, perr := MapPacketToUs(pl.tm, pkt.Pts, pkt.Duration)
		if perr != nil {
			continue
		}
		if end <= seg.Range.StartUs || start >= seg.Range.EndUs {
			continue
		}
		buf = append(buf, pkt.Data...)
	}
	return buf
}

// consumeAndCommit drives analysis, dedup, cache validation and checkpointed
// manifest commits until the queue drains or an interrupt/cancel occurs.
func (p *Pipeline) consumeAndCommit(
	ctx context.Context,
	plans []PlannedSource,
	digests []SourceDigest,
	state *CheckpointState,
) (*Manifest, error) {
	normBySource := map[string]Normalization{}
	digestBySource := map[string]string{}
	for _, pl := range plans {
		normBySource[pl.src.Path] = pl.norm
		digestBySource[pl.src.Path] = pl.digest.SHA256
	}

	// Reuse already committed report lines on resume.
	committedLines := append([]ReportLine(nil), state.CommittedLines...)
	seenHash := map[string]string{} // fingerprint hash -> first segment id
	for _, line := range committedLines {
		if line.DuplicateOf == "" {
			seenHash[line.Fingerprint] = line.SegmentID
		}
	}

	manifest := &Manifest{
		SchemaVersion: 1,
		TimeBaseUs:    1_000_000,
		Sources:       digests,
		Segments:      append([]ReportLine(nil), committedLines...),
	}

	for {
		item, ok := p.queue.Dequeue(ctx)
		if !ok {
			break
		}
		if p.cfg.SlowConsumer > 0 {
			select {
			case <-time.After(p.cfg.SlowConsumer):
			case <-ctx.Done():
				return manifest, WrapError(StageStream, KindCanceled, "consumer canceled", ErrCanceled)
			}
		}
		if item.Failed {
			// Decode/analysis failures never commit half-built output.
			continue
		}
		if state.IsCommitted(item.Segment.ID) {
			// Resumed run: skip recomputation, the line is already present.
			continue
		}

		norm := normBySource[item.Source]
		sourceSHA := digestBySource[item.Source]

		// Cache lookup validates source digest + track + normalization.
		fp, hit := p.cache.Lookup(item.Segment.ID, sourceSHA, item.TrackIndex, norm)
		if !hit {
			in := FingerprintInput{
				SegmentID:     item.Segment.ID,
				Source:        item.Source,
				TrackIndex:    item.TrackIndex,
				Normalization: norm,
				VideoSamples:  [][]byte{SampleHash(item.Payload)},
			}
			computed, err := ComputeFingerprint(in, sourceSHA)
			if err != nil {
				return manifest, err
			}
			fp = computed
			if err := p.cache.Store(item.Segment.ID, fp); err != nil {
				return manifest, err
			}
		}

		line := ReportLine{
			SegmentID:   item.Segment.ID,
			Source:      item.Source,
			Track:       item.TrackIndex,
			StartUs:     item.Segment.Range.StartUs,
			EndUs:       item.Segment.Range.EndUs,
			Fingerprint: fp.Hash,
			SourceSHA:   sourceSHA,
		}
		// Deterministic silence analysis over the segment's coded payload.
		if span := analyzeSegmentSilence(item, p.cfg.Silence); span != nil {
			line.Silence = span
		}
		if first, dup := seenHash[fp.Hash]; dup {
			line.DuplicateOf = first
		} else {
			seenHash[fp.Hash] = line.SegmentID
		}
		manifest.Segments = append(manifest.Segments, line)

		// Atomic checkpoint commit after each durable segment, persisting
		// both the id set and the full report row for exact resume.
		state.CommittedIDs = state.MarkCommitted(item.Segment.ID)
		state.CommittedLines = append(state.CommittedLines, line)
		// InputDigests is intentionally left as the full raw-input identity
		// set established in Run; the healthy-only digest table feeds Sources.
		state.TimeBaseUs = 1_000_000
		if err := p.checkpt.Commit(*state); err != nil {
			return manifest, err
		}

		p.metrics.Committed = len(state.CommittedIDs)
		if p.cfg.InterruptAfter > 0 && len(state.CommittedIDs) >= p.cfg.InterruptAfter {
			p.metrics.Interrupt = true
			p.queue.Cancel()
			return manifest, ErrInterrupt
		}
	}

	// Finalize counters BEFORE serialization so they are part of the
	// deterministic manifest rather than set after it is written.
	manifest.Committed = len(manifest.Segments)
	manifest.Skipped = p.metrics.SkippedCorrupt
	sum, err := p.writeManifest(manifest)
	if err != nil {
		return manifest, err
	}
	p.metrics.OutputSHA = sum
	return manifest, nil
}
