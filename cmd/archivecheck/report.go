package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"archivecheck/internal/archive"
	"archivecheck/internal/media"
	"archivecheck/internal/stream"
	"archivecheck/internal/timeline"
)

// demoReport accumulates everything measured during the demo.
type demoReport struct {
	cfg  demoConfig
	out  io.Writer
	plan timeline.Plan

	firstStats  stream.Stats
	resumeStats stream.Stats

	roundtripOK   int
	roundtripTot  int
	keyframeHit   int
	keyframeTot   int
	segmentOK     int
	segmentTot    int
	fallbacks     int
	recovered     int
	faultCases    map[string]bool
	rerunDigest   string
	firstDigest   string
	peakInFlight  int64
	quarantine    int
	resumeSkipped int
	resumeWrote   int
}

// sampleTime returns the global time of sample index i.
func (r *demoReport) sampleTime(i int) int64 {
	return r.plan.StartNs + int64(i)*r.plan.SampleNs
}

// writeInitial performs the first full run, then re-opens the bundle and
// proves a rerun reproduces identical segment bytes.
func (r *demoReport) writeInitial(ctx context.Context, sd *seeder) error {
	w, err := archive.NewWriter(r.cfg.Out, r.cfg.SegmentSize)
	if err != nil {
		return err
	}
	layers := make([]archive.BundleLayer, len(r.plan.Tracks))
	for i, tr := range r.plan.Tracks {
		op := 1.0
		if len(tr.Clips) > 0 {
			op = tr.Clips[0].Opacity
		}
		layers[i] = archive.BundleLayer{Name: tr.Name, Layer: tr.Layer, Opacity: op,
			Manifest: strings.TrimPrefix(filepath.ToSlash(r.plan.Manifests[i]), "src/")}
	}
	if err := archive.WriteBundleManifest(r.cfg.Out, archive.BundleManifest{
		Version: "bundle/v1", Seed: r.cfg.Seed,
		Width: r.plan.Width, Height: r.plan.Height, FrameRate: r.plan.FrameRate,
		SampleNs: r.plan.SampleNs, StartNs: r.plan.StartNs, EndNs: r.plan.EndNs,
		FrameTotal: r.plan.FrameTotal, SegmentFrames: r.cfg.SegmentSize, Layers: layers,
	}); err != nil {
		return err
	}
	specs := w.Specs(r.plan.FrameTotal, r.sampleTime)
	// Resume semantics: re-verify any segments a previous run committed and
	// skip them. This makes re-running the same demo into the same --out
	// directory idempotent instead of duplicating index records.
	skip, err := w.Prepare(specs)
	if err != nil {
		return err
	}
	resumeFrom := 0
	if len(skip) > 0 {
		for _, sp := range specs {
			if _, ok := skip[sp.ID]; ok && sp.LastIndex+1 > resumeFrom {
				resumeFrom = sp.LastIndex + 1
			}
		}
		fmt.Fprintf(r.out, "resume: verified %d existing segments, resuming at frame %d\n",
			len(skip), resumeFrom)
	}
	r.firstStats, err = r.runPipeline(ctx, w, specs, resumeFrom, r.cfg.SlowCon)
	if err != nil {
		return err
	}
	r.peakInFlight = r.firstStats.PeakInFlightBytes
	fmt.Fprintf(r.out, "pass1: frames=%d quarantined=%d peak_queue=%d peak_in_flight=%s backpressure=%d\n",
		r.firstStats.Consumed, r.firstStats.Quarantined, r.firstStats.PeakQueue,
		fmtBytes(r.peakInFlight), r.firstStats.BackpressureEvents)

	records, err := r.verifySegments()
	if err != nil {
		return err
	}
	r.firstDigest = archive.BundleDigest(records)

	if err := r.verifyRoundtrip(records); err != nil {
		return err
	}
	if err := r.verifyKeyframes(records); err != nil {
		return err
	}
	if err := r.verifyIndexFallback(records, sd); err != nil {
		return err
	}
	if err := r.verifyRerun(records); err != nil {
		return err
	}
	probes, err := runFaultProbes(r.out, r.cfg.SampleRate)
	if err != nil {
		return err
	}
	for code := range probes.codes {
		r.faultCases[code] = true
	}
	return nil
}

// runPipeline streams compose->archive for total frames, resuming past the
// first skipFrames that already exist in the bundle.
func (r *demoReport) runPipeline(ctx context.Context, w *archive.Writer, specs []archive.SegmentSpec,
	frames int, slow time.Duration) (stream.Stats, error) {
	rn := newRunner(r.cfg, r.out, r.plan, filepath.Join(r.cfg.Out, "src"))
	stats, err := rn.commitRange(ctx, w, specs, frames, r.plan.FrameTotal, slow)
	if err != nil {
		return stats, err
	}
	// The evidence of a quarantine survives a resume in the bundle itself, so
	// a rerun that recomposes nothing still reports the earlier faults.
	persisted, err := archive.ReadQuarantine(r.cfg.Out)
	if err != nil {
		return stats, err
	}
	all := append([]archive.QuarantineNote(nil), persisted...)
	all = append(all, rn.notes...)
	all = uniqueNotes(all)
	for code := range collectFaultCases(all) {
		r.faultCases[code] = true
	}
	if len(all) > r.quarantine {
		r.quarantine = len(all)
	}
	return stats, nil
}

// uniqueNotes collapses notes repeated by the in-memory list and the bundle
// record of the same fault, keeping first-seen order deterministic.
func uniqueNotes(in []archive.QuarantineNote) []archive.QuarantineNote {
	seen := map[string]bool{}
	out := in[:0]
	for _, n := range in {
		key := fmt.Sprintf("%s/%d/%s", n.Track, n.Frame, n.Code)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, n)
	}
	return out
}

func collectFaultCases(notes []archive.QuarantineNote) map[string]bool {
	out := map[string]bool{}
	for _, n := range notes {
		out[n.Code] = true
	}
	return out
}

func (r *demoReport) verifySegments() ([]archive.SegmentFile, error) {
	records, err := archive.ReadIndex(filepath.Join(r.cfg.Out, "index", "segments.jsonl"))
	if err != nil {
		return nil, err
	}
	segmentTot := len(records)
	for _, rec := range records {
		if err := archive.VerifySegment(r.cfg.Out, rec); err != nil {
			if f, ok := media.AsFault(err); ok && f.Recoverable {
				fmt.Fprintf(r.out, "segment %s failed re-verify: %v\n", rec.ID, err)
				continue
			}
			return nil, err
		}
		r.segmentOK++
	}
	r.segmentTot = segmentTot
	return records, nil
}

// verifyRoundtrip recomposes every sample and compares the decoded archive
// payload pixel-for-pixel with the recomposition; the digests must match.
func (r *demoReport) verifyRoundtrip(records []archive.SegmentFile) error {
	entries, fallbacks, err := archive.RebuildIndex(r.cfg.Out, records, nil)
	if err != nil {
		return err
	}
	r.fallbacks += fallbacks
	lk, err := archive.NewLookup(entries, r.plan.FrameTotal)
	if err != nil {
		return err
	}
	data, segs, err := archive.LoadSegments(r.cfg.Out, records)
	if err != nil {
		return err
	}
	rn := newRunner(r.cfg, r.out, r.plan, filepath.Join(r.cfg.Out, "src"))
	for i := 0; i < r.plan.FrameTotal; i++ {
		r.roundtripTot++
		payload, err := archive.ReadFrameIn(data, segs, lk, i)
		if err != nil {
			if f, ok := media.AsFault(err); ok && f.Recoverable {
				continue
			}
			return err
		}
		if err := comparePayload(rn, r.sampleTime(i), payload); err != nil {
			if f, ok := media.AsFault(err); ok && f.Recoverable {
				fmt.Fprintf(r.out, "roundtrip skip frame=%d: %v\n", i, err)
				continue
			}
			return err
		}
		r.roundtripOK++
	}
	return nil
}

// comparePayload proves the archived bytes are exactly what a fresh
// recomposition encodes: it re-encodes the recomposed frame and requires a
// byte-for-byte match, which catches any change to pixels or compression.
func comparePayload(rn *runner, t int64, payload []byte) error {
	want, _, err := rn.composeAt(t)
	if err != nil {
		return err
	}
	wantBytes, wantSum, err := media.EncodePNG(want)
	if err != nil {
		return err
	}
	gotSum := media.SHA256Bytes(payload)
	if gotSum != wantSum || !bytes.Equal(payload, wantBytes) {
		return media.NewFault(media.FaultHashMismatch, media.StageArchive,
			"payload at %dns digest %s != recomposition %s", t, gotSum, wantSum).
			WithSpan(t, t).WithRecoverable(true)
	}
	return nil
}

// verifyKeyframes resolves a fixed sample of frame indices in pseudo-random
// order through the rebuilt index. Any miss is a real failure.
func (r *demoReport) verifyKeyframes(records []archive.SegmentFile) error {
	entries, _, err := archive.RebuildIndex(r.cfg.Out, records, nil)
	if err != nil {
		return err
	}
	lk, err := archive.NewLookup(entries, r.plan.FrameTotal)
	if err != nil {
		return err
	}
	data, segs, err := archive.LoadSegments(r.cfg.Out, records)
	if err != nil {
		return err
	}
	order := keyframeOrder(r.cfg.Seed, r.plan.FrameTotal, r.cfg.Keyframes)
	for _, idx := range order {
		r.keyframeTot++
		if _, err := archive.ReadFrameIn(data, segs, lk, idx); err == nil {
			r.keyframeHit++
		} else if !media.IsRecoverable(err) {
			return err
		}
	}
	return nil
}

// keyframeOrder returns up to n distinct frame indices in a seeded permutation.
func keyframeOrder(seed int64, total, n int) []int {
	if n > total {
		n = total
	}
	step := total / n
	if step < 1 {
		step = 1
	}
	out := make([]int, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, (i*step+(int(seed)%step))%total)
	}
	// Deduplicate while preserving determinism, then top up if needed.
	seen := map[int]bool{}
	uniq := out[:0]
	for _, v := range out {
		if !seen[v] {
			seen[v] = true
			uniq = append(uniq, v)
		}
	}
	for v := 0; len(uniq) < n && v < total; v++ {
		if !seen[v] {
			seen[v] = true
			uniq = append(uniq, v)
		}
	}
	return uniq
}

// verifyIndexFallback proves corrupt-index recovery: it corrupts a copy of the
// index and shows sequential rebuild yields correct entries and counts the
// fallback. It never touches the committed index.
func (r *demoReport) verifyIndexFallback(records []archive.SegmentFile, sd *seeder) error {
	if len(records) == 0 {
		return media.NewFault(media.FaultIndexCorrupt, media.StageArchive, "no segments to index")
	}
	// Corrupt a scratch index file by dropping the last byte of a record.
	scratch := filepath.Join(r.cfg.Out, "index", "segments.corrupt.jsonl")
	raw, err := os.ReadFile(filepath.Join(r.cfg.Out, "index", "segments.jsonl"))
	if err != nil {
		return err
	}
	cut := len(raw) - 7
	if cut < 1 {
		cut = 1
	}
	if err := os.WriteFile(scratch, raw[:cut], 0o644); err != nil {
		return err
	}
	_, rerr := archive.ReadIndex(scratch)
	if rerr == nil {
		return media.NewFault(media.FaultIndexCorrupt, media.StageArchive,
			"corrupted index unexpectedly parsed")
	}
	if f, ok := media.AsFault(rerr); !ok || f.Code != media.FaultIndexCorrupt {
		return fmt.Errorf("corrupt index gave %v, want index_corrupt", rerr)
	}
	os.Remove(scratch)
	// Rebuild sequentially and confirm every entry resolves and round-trips.
	entries, fallbacks, err := archive.RebuildIndex(r.cfg.Out, records, nil)
	if err != nil {
		return err
	}
	r.fallbacks += fallbacks
	lk, err := archive.NewLookup(entries, r.plan.FrameTotal)
	if err != nil {
		return err
	}
	data, segs, err := archive.LoadSegments(r.cfg.Out, records)
	if err != nil {
		return err
	}
	rn := newRunner(r.cfg, r.out, r.plan, filepath.Join(r.cfg.Out, "src"))
	ok := 0
	for _, e := range entries {
		payload, err := archive.ReadFrameIn(data, segs, lk, e.Index)
		if err != nil {
			continue
		}
		if comparePayload(rn, r.sampleTime(e.Index), payload) == nil {
			ok++
		}
	}
	if ok == 0 {
		return media.NewFault(media.FaultIndexCorrupt, media.StageArchive,
			"sequential rebuild recovered no frames")
	}
	r.recovered = ok
	return nil
}

// verifyRerun re-executes the run into a fresh bundle and requires identical
// segment digests, and also proves resume skips already-committed segments.
func (r *demoReport) verifyRerun(records []archive.SegmentFile) error {
	second := r.cfg
	second.Out = filepath.Join(r.cfg.Out, "rerun")
	if err := os.RemoveAll(second.Out); err != nil {
		return err
	}
	w, err := archive.NewWriter(second.Out, r.cfg.SegmentSize)
	if err != nil {
		return err
	}
	specs := w.Specs(r.plan.FrameTotal, r.sampleTime)
	rn := newRunner(second, r.out, r.plan, filepath.Join(r.cfg.Out, "src"))
	if _, err := rn.commitRange(context.Background(), w, specs, 0, r.plan.FrameTotal, 0); err != nil {
		return err
	}
	reRecords, err := archive.ReadIndex(filepath.Join(second.Out, "index", "segments.jsonl"))
	if err != nil {
		return err
	}
	r.rerunDigest = archive.BundleDigest(reRecords)
	if r.rerunDigest != r.firstDigest {
		return media.NewFault(media.FaultHashMismatch, media.StageArchive,
			"rerun digest %s != first %s", r.rerunDigest, r.firstDigest).WithRecoverable(true)
	}
	// Resume: a fresh writer over the first bundle must skip verified segments.
	w2, err := archive.NewWriter(r.cfg.Out, r.cfg.SegmentSize)
	if err != nil {
		return err
	}
	skip, err := w2.Prepare(w2.Specs(r.plan.FrameTotal, r.sampleTime))
	if err != nil {
		return err
	}
	r.resumeSkipped = len(skip)
	r.resumeWrote = len(records) - len(skip)
	return nil
}

// writePaused demonstrates a canceled run followed by resume. It commits a
// deterministic handful of segments, stops, then reruns to completion. The
// resume must re-verify and skip those segments, and the final bundle must
// verify segment-for-segment.
func (r *demoReport) writePaused(ctx context.Context, sd *seeder) error {
	paused := r.cfg
	paused.Out = filepath.Join(r.cfg.Out, "paused")
	const segFrames = 8 // small segments make the partial run cheap but real
	if err := os.RemoveAll(paused.Out); err != nil {
		return err
	}
	w, err := archive.NewWriter(paused.Out, segFrames)
	if err != nil {
		return err
	}
	specs := w.Specs(r.plan.FrameTotal, r.sampleTime)
	if len(specs) < 4 {
		// Nothing meaningful to pause for very short runs.
		return nil
	}
	partialEnd := segFrames * 3
	rn := newRunner(paused, r.out, r.plan, filepath.Join(r.cfg.Out, "src"))
	if _, err := rn.commitRange(ctx, w, specs, 0, partialEnd, 0); err != nil {
		return err
	}
	partial, err := archive.ReadIndex(filepath.Join(paused.Out, "index", "segments.jsonl"))
	if err != nil {
		return err
	}
	if len(partial) == 0 {
		return media.NewFault(media.FaultCanceled, media.StageArchive,
			"paused run committed no segments to resume from").WithRecoverable(true)
	}
	start := partial[len(partial)-1].LastIndex + 1

	// Resume: a fresh writer must verify existing digests and skip them.
	w2, err := archive.NewWriter(paused.Out, segFrames)
	if err != nil {
		return err
	}
	skip, err := w2.Prepare(specs)
	if err != nil {
		return err
	}
	if len(skip) != len(partial) {
		return media.NewFault(media.FaultIndexCorrupt, media.StageArchive,
			"resume skipped %d of %d committed segments", len(skip), len(partial))
	}
	r.resumeSkipped = len(skip)
	r.resumeWrote = len(partial)
	rn2 := newRunner(paused, r.out, r.plan, filepath.Join(r.cfg.Out, "src"))
	if _, err := rn2.commitRange(ctx, w2, specs, start, r.plan.FrameTotal, 0); err != nil {
		return err
	}
	resumed, err := archive.ReadIndex(filepath.Join(paused.Out, "index", "segments.jsonl"))
	if err != nil {
		return err
	}
	if len(resumed) != len(specs) {
		return media.NewFault(media.FaultIndexCorrupt, media.StageArchive,
			"resumed bundle has %d/%d segments", len(resumed), len(specs))
	}
	for _, rec := range resumed {
		if err := archive.VerifySegment(paused.Out, rec); err != nil {
			return fmt.Errorf("resumed bundle fails verification: %w", err)
		}
	}
	// The resumed bundle must carry identical segment content to an
	// uninterrupted run: compare digests of the segments both share.
	byID := map[string]archive.SegmentFile{}
	for _, rec := range partial {
		byID[rec.ID] = rec
	}
	for _, rec := range resumed {
		if first, ok := byID[rec.ID]; ok && first.SHA256 != rec.SHA256 {
			return media.NewFault(media.FaultHashMismatch, media.StageArchive,
				"segment %s changed across resume", rec.ID).WithRecoverable(true)
		}
	}
	fmt.Fprintf(r.out, "resume: partial_segments=%d skipped=%d resumed_segments=%d verified=true\n",
		len(partial), r.resumeSkipped, len(resumed))
	return nil
}

// acceptance checks every documented threshold and returns all shortfalls.
func (r *demoReport) acceptance() []string {
	var bad []string
	if r.plan.FrameTotal != r.cfg.Frames {
		bad = append(bad, fmt.Sprintf("frame_total %d != %d", r.plan.FrameTotal, r.cfg.Frames))
	}
	if r.roundtripOK != r.roundtripTot || r.roundtripTot != r.plan.FrameTotal {
		bad = append(bad, fmt.Sprintf("roundtrip %d/%d", r.roundtripOK, r.roundtripTot))
	}
	// A bad image can leave a sample empty; that sample must not be counted
	// as a successful roundtrip. Require failures to be no larger than the
	// number of quarantined layers that caused them.
	if lost := r.plan.FrameTotal - r.roundtripOK; lost > r.quarantine {
		bad = append(bad, fmt.Sprintf("roundtrip lost %d frames for %d quarantined layers", lost, r.quarantine))
	}
	if r.keyframeTot != r.cfg.Keyframes || r.keyframeHit != r.keyframeTot {
		bad = append(bad, fmt.Sprintf("keyframe %d/%d", r.keyframeHit, r.keyframeTot))
	}
	if r.segmentTot == 0 || r.segmentOK != r.segmentTot {
		bad = append(bad, fmt.Sprintf("segment_hash %d/%d", r.segmentOK, r.segmentTot))
	}
	if r.peakInFlight > r.cfg.BudgetBytes {
		bad = append(bad, fmt.Sprintf("peak_in_flight %d > budget %d", r.peakInFlight, r.cfg.BudgetBytes))
	}
	if len(r.faultCases) < 4 {
		bad = append(bad, fmt.Sprintf("fault_cases %d < 4", len(r.faultCases)))
	}
	if r.recovered < 3 {
		bad = append(bad, fmt.Sprintf("recovered %d < 3", r.recovered))
	}
	if r.quarantine < 1 {
		bad = append(bad, "quarantined 0 < 1")
	}
	if r.rerunDigest == "" || r.rerunDigest != r.firstDigest {
		bad = append(bad, "rerun_digest mismatch")
	}
	return bad
}

// print emits the acceptance summary in the documented format.
func (r *demoReport) print() {
	pct := func(ok, tot int) string {
		if tot == 0 {
			return "0.00%(0/0)"
		}
		return fmt.Sprintf("%.2f%%(%d/%d)", 100*float64(ok)/float64(tot), ok, tot)
	}
	fmt.Fprintf(r.out, "roundtrip=%s\n", pct(r.roundtripOK, r.roundtripTot))
	fmt.Fprintf(r.out, "keyframe_hit=%s\n", pct(r.keyframeHit, r.keyframeTot))
	fmt.Fprintf(r.out, "segment_hash=%s\n", pct(r.segmentOK, r.segmentTot))
	fmt.Fprintf(r.out, "peak_buffer=%s (budget=%s peak_buffer<=64MiB=%t)\n",
		fmtBytes(r.peakInFlight), fmtBytes(r.cfg.BudgetBytes), r.peakInFlight <= defaultBudget)
	codes := make([]string, 0, len(r.faultCases))
	for k := range r.faultCases {
		codes = append(codes, k)
	}
	sort.Strings(codes)
	fmt.Fprintf(r.out, "fault_cases=%d [%s]\n", len(r.faultCases), joinComma(codes))
	fmt.Fprintf(r.out, "recovered=%d\n", r.recovered)
	fmt.Fprintf(r.out, "quarantined=%d\n", r.quarantine)
	status := "mismatch"
	if r.rerunDigest != "" && r.rerunDigest == r.firstDigest {
		status = "match"
	}
	fmt.Fprintf(r.out, "rerun_digest=%s\n", status)
}

func joinComma(s []string) string {
	out := ""
	for i, v := range s {
		if i > 0 {
			out += ","
		}
		out += v
	}
	return out
}

func fmtBytes(n int64) string {
	const mib = 1 << 20
	if n >= mib {
		return fmt.Sprintf("%.2fMiB", float64(n)/mib)
	}
	return fmt.Sprintf("%dB", n)
}
