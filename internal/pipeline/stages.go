package pipeline

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync/atomic"

	"github.com/asticode/go-astiav"

	"archivectl/internal/checkpoint"
	"archivectl/internal/fingerprint"
	"archivectl/internal/manifest"
	"archivectl/internal/media"
	"archivectl/internal/model"
	"archivectl/internal/rtp"
	"archivectl/internal/rtpf"
	"archivectl/internal/silence"
	"archivectl/internal/transcode"
)

// element is one depacketized access unit tagged with its unified time.
type element struct {
	au        *rtp.AccessUnit
	us        int64
	uncertain bool
	order     int
}

// readStage parses, reorders and emits packets. The channel send blocks, so a
// slow consumer propagates backpressure to the file reader.
func (r *runner) readStage(ctx context.Context, reader *rtpf.Reader, out chan<- *rtpf.Record, stop <-chan struct{}) error {
	// RTP sequence numbers are per stream; each stream needs its own window.
	reorderers := map[uint8]*rtpf.Reorderer{
		r.cfg.VideoPT: rtpf.NewReorderer(r.cfg.ReorderWindow, r.faults),
		r.cfg.AudioPT: rtpf.NewReorderer(r.cfg.ReorderWindow, r.faults),
	}
	defer func() {
		reord := 0
		for _, re := range reorderers {
			reord += re.Reordered()
		}
		r.counters.Reordered = reord
	}()
	emit := func(rec *rtpf.Record) error {
		select {
		case out <- rec:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-stop:
			return errStopped
		}
	}
	for {
		rec, err := reader.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			var te *rtpf.TruncatedError
			if errors.As(err, &te) {
				r.faults.Add(te.Fault)
				r.counters.Truncated++
				break
			}
			return err
		}
		r.counters.Received++
		if rec.Fault != nil {
			r.faults.Add(*rec.Fault)
			r.counters.Corrupt++
			continue
		}
		if rec.Packet.Kind != rtpf.KindRTP {
			continue
		}
		re, ok := reorderers[rec.Packet.PT]
		if !ok {
			continue
		}
		for _, ready := range re.Push(rec) {
			if err := emit(ready); err != nil {
				return classifyStop(err)
			}
			r.counters.Emitted++
		}
	}
	pts := make([]uint8, 0, len(reorderers))
	for pt := range reorderers {
		pts = append(pts, pt)
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i] < pts[j] })
	for _, pt := range pts {
		for _, ready := range reorderers[pt].Flush() {
			if err := emit(ready); err != nil {
				return classifyStop(err)
			}
			r.counters.Emitted++
		}
	}
	r.counters.Dropped = r.faults.Count(model.ClassDroppedPacket)
	r.counters.Late = r.faults.Count(model.ClassLatePacket)
	r.counters.Duplicate = r.faults.Count(model.ClassDuplicatePacket)
	return nil
}

// depacketizeStage turns reordered packets into timestamped access units.
func (r *runner) depacketizeStage(ctx context.Context, in <-chan *rtpf.Record, out chan<- *element) error {
	vdep := rtp.NewDepacketizer(rtp.Video, r.cfg.VideoPT)
	adep := rtp.NewDepacketizer(rtp.Audio, r.cfg.AudioPT)
	order := 0
	send := func(au *rtp.AccessUnit) error {
		if au == nil {
			return nil
		}
		s := r.tl.Map(au.SSRC, au.RTPTS)
		el := &element{au: au, us: s.Us, uncertain: s.Uncertain || !s.Known, order: order}
		order++
		select {
		case out <- el:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for rec := range in {
		if ctx.Err() != nil {
			return nil
		}
		var dep *rtp.Depacketizer
		switch rec.Packet.PT {
		case r.cfg.VideoPT:
			dep = vdep
		case r.cfg.AudioPT:
			dep = adep
		default:
			continue
		}
		aus, err := dep.Push(rec)
		if err != nil {
			r.faults.Add(model.NewFault(model.ClassCorruptHeader, &rec.RecvSeq, err.Error()))
			r.counters.Corrupt++
			continue
		}
		for _, au := range aus {
			if err := send(au); err != nil {
				return classifyStop(err)
			}
		}
	}
	for _, au := range vdep.Flush() {
		if err := send(au); err != nil {
			return classifyStop(err)
		}
	}
	for _, au := range adep.Flush() {
		if err := send(au); err != nil {
			return classifyStop(err)
		}
	}
	return nil
}

// consumeStage decodes access units and drives the segmenter and detector.
func (r *runner) consumeStage(ctx context.Context, in <-chan *element, outDir string) error {
	var pending []*element
	videoCount := 0
	lastVideoUS := int64(0)
	for el := range in {
		if ctx.Err() != nil {
			return nil
		}
		if el.au.Kind == rtp.Audio {
			if err := r.handleAudio(el); err != nil {
				return err
			}
			continue
		}
		pending = append(pending, el)
		// Decode in arrival order; the decoder may emit zero or several frames
		// per access unit when B-frames or reordering delay applies.
		for len(pending) > 0 {
			pe := pending[0]
			frames, err := r.vdec.Decode(pe.au)
			if err != nil {
				if transcode.IsDecodeError(err) {
					r.faults.Add(model.NewFault(model.ClassDecodeError, recvPtr(pe.au.RecvSeqs), err.Error()))
					r.counters.Corrupt++
					pending = pending[1:]
					continue
				}
				return err
			}
			pending = pending[1:]
			for _, df := range frames {
				vel := media.VideoElement{
					Keyframe:  df.Key,
					Index:     r.frameIdx,
					PTS:       pe.us,
					Uncertain: pe.uncertain,
					RecvSeqs:  df.RecvSeqs,
					Frame:     df.Frame,
				}
				lastVideoUS = pe.us
				r.lastFrameUS = pe.us
				closed := r.seg.Push(vel)
				r.frameIdx++
				videoCount++
				r.vframes = append(r.vframes, vel)
				for _, s := range closed {
					if err := r.emitSegment(ctx, s, outDir); err != nil {
						freePending(r.vframes)
						return err
					}
					if r.cfg.StopAfter > 0 && r.committed >= r.cfg.StopAfter {
						r.paused = true
						if err := r.persist(outDir, false); err != nil {
							return err
						}
						return model.ErrPaused
					}
				}
				// Release frames that belong to closed segments.
				r.trimFrames()
			}
		}
		r.sampleMemory()
	}
	frames, err := r.vdec.Flush()
	if err != nil && !transcode.IsDecodeError(err) {
		return err
	}
	for _, df := range frames {
		vel := media.VideoElement{Keyframe: df.Key, Index: r.frameIdx, PTS: lastVideoUS, Frame: df.Frame}
		r.lastFrameUS = lastVideoUS
		closed := r.seg.Push(vel)
		r.frameIdx++
		videoCount++
		r.vframes = append(r.vframes, vel)
		for _, s := range closed {
			if err := r.emitSegment(ctx, s, outDir); err != nil {
				freePending(r.vframes)
				return err
			}
		}
	}
	r.videoFrames = videoCount
	return nil
}

// handleAudio decodes one audio unit and feeds the silence detector, keeping
// only the PCM of the still open segment.
func (r *runner) handleAudio(el *element) error {
	decoded, err := r.adec.Decode(el.au)
	if err != nil {
		if transcode.IsDecodeError(err) {
			r.faults.Add(model.NewFault(model.ClassDecodeError, recvPtr(el.au.RecvSeqs), err.Error()))
			r.counters.Corrupt++
			return nil
		}
		return err
	}
	// Only per-segment PCM and running counters are kept; frames from closed
	// segments are released so memory does not grow with the archive length.
	if el.au.LostGap {
		samples := r.cfg.AudioSpec.FrameSize
		ae := media.AudioElement{Index: r.audioFrames, PTS: el.us, Samples: samples, Missing: true, Uncertain: true}
		r.audioFrames++
		r.unknownAudioMSAcc += int64(samples) * 1000 / int64(r.cfg.AudioSpec.SampleRate)
		r.audioBuf = append(r.audioBuf, transcode.AudioFrame{PTS: el.us, Samples: samples, Missing: true})
		r.det.Push(ae)
		return nil
	}
	for i, d := range decoded {
		pts := el.us + int64(i*d.Samples)*1_000_000/int64(r.cfg.AudioSpec.SampleRate)
		if d.Lost {
			r.unknownAudioMSAcc += int64(d.Samples) * 1000 / int64(r.cfg.AudioSpec.SampleRate)
		}
		ae := media.AudioElement{
			Index:     r.audioFrames,
			PTS:       pts,
			Samples:   d.Samples,
			Data:      d.Data,
			Uncertain: el.uncertain,
			Missing:   d.Lost,
			RecvSeqs:  d.RecvSeqs,
		}
		r.audioFrames++
		r.audioBuf = append(r.audioBuf, transcode.AudioFrame{PTS: pts, Samples: d.Samples, Data: d.Data, Missing: d.Lost})
		r.det.Push(ae)
	}
	r.dropConsumedAudio()
	return nil
}

// dropConsumedAudio keeps audio at or after the open segment start. When no
// segment is open the buffer is released entirely: a segment that closes must
// already have consumed its audio, and the next segment cannot need it.
func (r *runner) dropConsumedAudio() {
	if !r.seg.Open() {
		r.audioBuf = r.audioBuf[:0]
		return
	}
	start := r.seg.StartUS()
	keep := r.audioBuf[:0]
	for _, a := range r.audioBuf {
		if a.PTS >= start {
			keep = append(keep, a)
		}
	}
	r.audioBuf = keep
}

// trimFrames releases decoded pictures and their element entries that no open
// segment needs. Entries are dropped, not just freed, so memory stays bounded
// regardless of the archive length.
func (r *runner) trimFrames() {
	if len(r.vframes) == 0 {
		return
	}
	if !r.seg.Open() {
		// No segment is open, but a following range will start at the last
		// closed boundary. Keep frames at or after that boundary: those before
		// it belong only to already emitted segments.
		keepFrom := r.seg.NextIndexFrameStart()
		cut := 0
		for cut < len(r.vframes) && r.vframes[cut].Index < keepFrom {
			if fr, ok := r.vframes[cut].Frame.(*astiav.Frame); ok && fr != nil {
				fr.Free()
			}
			cut++
		}
		if cut > 0 {
			r.vframes = append(r.vframes[:0], r.vframes[cut:]...)
		}
		return
	}
	start := r.seg.StartIdx()
	cut := 0
	for cut < len(r.vframes) && r.vframes[cut].Index < start {
		if fr, ok := r.vframes[cut].Frame.(*astiav.Frame); ok && fr != nil {
			fr.Free()
		}
		cut++
	}
	if cut > 0 {
		r.vframes = append(r.vframes[:0], r.vframes[cut:]...)
	}
}

// emitSegment slices, encodes, fingerprints and commits a segment.
func (r *runner) emitSegment(ctx context.Context, s media.Segment, outDir string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	if r.state.Has(s.Index) {
		r.skipped++
		return nil
	}
	var vf []media.VideoElement
	for _, f := range r.vframes {
		if f.Index >= s.FromVideoIdx && f.Index <= s.ToVideoIdx {
			vf = append(vf, f)
		}
	}
	if len(vf) == 0 {
		return nil
	}
	if !vf[0].Keyframe {
		return &model.UnrecoverableError{Fault: model.NewFault(model.ClassSegmentBoundary, recvPtr(vf[0].RecvSeqs), "segment does not begin on a keyframe")}
	}
	if s.ToUS <= s.FromUS {
		s.ToUS = s.FromUS + int64(len(vf))*1000/int64(maxInt(r.cfg.VideoSpec.FPS, 1))
	}
	name := fmt.Sprintf("seg-%03d.mkv", s.Index)
	var audioIn []transcode.AudioFrame
	for _, a := range r.audioBuf {
		if a.PTS >= s.FromUS && a.PTS < s.ToUS {
			audioIn = append(audioIn, a)
		}
	}
	res, err := r.engine.Encode(name, vf, audioIn)
	if err != nil {
		freeFrames(vf)
		return err
	}
	fp := r.fingerprintSegment(vf, audioIn)
	finalPath := filepath.Join(outDir, name)
	if err := os.Rename(res.Path, finalPath); err != nil {
		freeFrames(vf)
		return model.ClassifyIO(err, nil, "finalize segment file")
	}
	info, err := os.Stat(finalPath)
	if err != nil {
		freeFrames(vf)
		return model.ClassifyIO(err, nil, "stat segment file")
	}
	sum, _, err := manifest.HashFile(finalPath)
	if err != nil {
		freeFrames(vf)
		return model.ClassifyIO(err, nil, "hash segment")
	}
	first, last := segRecvRange(vf)
	src := fingerprint.SourceRange{FirstRecv: first, LastRecv: last, FromUS: s.FromUS, ToUS: s.ToUS, Product: s.Index, Truncated: s.Truncated}
	deduped := false
	productIdx := s.Index
	if kept, ok := r.dedupIndex[fp.Value]; ok {
		deduped = true
		productIdx = kept
		r.sourceOf[fp.Value] = append(r.sourceOf[fp.Value], src)
		r.attachDuplicateSource(kept, src)
		r.faults.Add(model.NewFault(model.ClassDuplicateRetry, recvPtr(vf[0].RecvSeqs), fmt.Sprintf("segment %d repeats artifact %d", s.Index, kept)))
		os.Remove(finalPath)
	} else {
		r.dedupIndex[fp.Value] = s.Index
		r.bytesSoFar += info.Size()
	}
	sp := manifest.SegmentProduct{
		Index:        s.Index,
		Name:         name,
		FromUS:       s.FromUS,
		ToUS:         s.ToUS,
		DurationMS:   (s.ToUS - s.FromUS) / 1000,
		FromVideoIdx: s.FromVideoIdx,
		ToVideoIdx:   s.ToVideoIdx,
		Truncated:    s.Truncated,
		TruncReason:  s.TruncReason,
		Uncertain:    s.Uncertain,
		FirstRecvSeq: first,
		LastRecvSeq:  last,
		RTPRanges:    []media.SeqRange{{First: first, Last: last}},
		SHA256:       sum,
		DuplicateOf:  productIdx,
		Deduped:      deduped,
		Fingerprint:  fp,
		SourceRanges: dedupSources(r.sourceOf[fp.Value], deduped),
	}
	if !deduped {
		sp.Bytes = info.Size()
		if sp.DurationMS > 0 {
			sp.BitrateBps = info.Size() * 8 * 1000 / sp.DurationMS
		}
	}
	sp.Silence = r.segmentSilence(audioIn, s.FromUS)
	r.segments = append(r.segments, sp)
	r.committed++
	if s.ToUS/1000 > r.durationMS {
		r.durationMS = s.ToUS / 1000
	}
	if len(vf) > 0 {
		r.segmentEndFrameUS[s.Index] = vf[len(vf)-1].PTS
	}

	// The segment file is on disk; now advance the checkpoint and rewrite the
	// manifest. A resume never touches this index again.
	cs := checkpoint.CommittedSegment{Index: s.Index, Name: name, SHA256: sum, Bytes: sp.Bytes, Product: sp}
	r.state.AddSegment(cs, last, s.Index+1)
	if err := r.persist(outDir, false); err != nil {
		return err
	}
	freeFrames(vf)
	return nil
}

// fingerprintSegment hashes canonical audio windows and keyframe payloads.
func (r *runner) fingerprintSegment(vf []media.VideoElement, audioIn []transcode.AudioFrame) fingerprint.Fingerprint {
	acc := fingerprint.NewAudioAccumulator(r.cfg.AudioSpec.SampleRate, r.cfg.AudioSpec.Channels)
	for _, a := range audioIn {
		if !a.Missing && len(a.Data) > 0 {
			acc.Add(a.Data)
		}
	}
	// Video identity comes from the decoded keyframe pictures, not frame
	// indices, so byte-identical content in another position hashes the same.
	var sigs []string
	for _, f := range vf {
		if !f.Keyframe {
			continue
		}
		fr, ok := f.Frame.(*astiav.Frame)
		if !ok || fr == nil {
			continue
		}
		img, err := frameImage(fr)
		if err != nil {
			continue
		}
		sigs = append(sigs, fingerprint.KeyframeSignature(img))
	}
	return fingerprint.New(acc.Digest(), fingerprint.SignatureDigest(sigs), r.params)
}

func segRecvRange(frames []media.VideoElement) (uint64, uint64) {
	var first, last uint64
	seen := false
	for _, f := range frames {
		for _, rr := range f.RecvSeqs {
			if !seen || rr < first {
				first = rr
			}
			if !seen || rr > last {
				last = rr
			}
			seen = true
		}
	}
	return first, last
}

func freeFrames(vf []media.VideoElement) {
	for _, f := range vf {
		if fr, ok := f.Frame.(*astiav.Frame); ok && fr != nil {
			fr.Free()
		}
	}
}

func freePending(vf []media.VideoElement) { freeFrames(vf) }

func recvPtr(seqs []uint64) *uint64 {
	if len(seqs) == 0 {
		return nil
	}
	v := seqs[0]
	return &v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

var errStopped = errors.New("pipeline: stopped")

func classifyStop(err error) error {
	if errors.Is(err, errStopped) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// sampleMemory tracks the peak resident set for the memory budget check. RSS
// includes FFmpeg's native buffers, so the reported peak reflects the whole
// process rather than the Go heap alone. On platforms without getrusage the
// Go heap is used as a fallback.
func (r *runner) sampleMemory() {
	mb := residentMB()
	for {
		cur := atomic.LoadInt64(&r.peakMem)
		if mb <= cur || atomic.CompareAndSwapInt64(&r.peakMem, cur, mb) {
			return
		}
	}
}

// residentMB returns the process peak resident set in mebibytes.
func residentMB() int64 {
	if v, ok := peakRSSMB(); ok {
		return v
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc) / (1 << 20)
}

// frameImage converts a decoded frame to a Go image for fingerprinting.
func frameImage(fr *astiav.Frame) (image.Image, error) {
	img, err := fr.Data().GuessImageFormat()
	if err != nil {
		return nil, err
	}
	if err := fr.Data().ToImage(img); err != nil {
		return nil, err
	}
	return img, nil
}

// segmentSilence runs the detector over just this segment's audio so the
// manifest can attribute silence to the right product during the live run.
func (r *runner) segmentSilence(audioIn []transcode.AudioFrame, fromUS int64) []silence.Silence {
	if len(audioIn) == 0 {
		return nil
	}
	d := silence.New(silence.Config{ThresholdDBFS: r.cfg.SilenceDBFS, MinDurationMS: r.cfg.SilenceMinMS}, r.cfg.AudioSpec)
	for i, a := range audioIn {
		ae := media.AudioElement{Index: i, PTS: a.PTS - fromUS, Samples: a.Samples, Data: a.Data, Missing: a.Missing}
		d.Push(ae)
	}
	res := d.Finish()
	for i := range res.Silences {
		res.Silences[i].FromUS += fromUS
		res.Silences[i].ToUS += fromUS
	}
	return res.Silences
}

// attachDuplicateSource records a duplicate's source range on the kept product
// so the manifest lists every range that produced the artifact. The checkpoint
// copy is updated too, otherwise a later resume would rebuild the kept product
// without the ranges it has since accumulated.
func (r *runner) attachDuplicateSource(kept int, src fingerprint.SourceRange) {
	for i := range r.segments {
		if r.segments[i].Index == kept {
			r.segments[i].SourceRanges = append(r.segments[i].SourceRanges, src)
			break
		}
	}
	for i := range r.state.Segments {
		if r.state.Segments[i].Index == kept {
			r.state.Segments[i].Product.SourceRanges = append(r.state.Segments[i].Product.SourceRanges, src)
			break
		}
	}
}

// dedupSources filters the source ranges attached to a product. The kept
// product starts with no duplicate sources; a dropped duplicate carries its
// own range for traceability.
func dedupSources(all []fingerprint.SourceRange, deduped bool) []fingerprint.SourceRange {
	if !deduped {
		return nil
	}
	return append([]fingerprint.SourceRange(nil), all...)
}

// fatalIO classifies a filesystem failure that prevents starting or continuing
// a run. Any failure to create the output layout is unrecoverable regardless of
// errno, while a full disk carries its own class.
func fatalIO(err error, detail string) error {
	f := model.ClassifyIO(err, nil, detail)
	f.Severity = model.SeverityUnrecoverable
	return &model.UnrecoverableError{Fault: f, Err: err}
}
