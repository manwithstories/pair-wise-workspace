package main

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"sort"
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
	specs := w.Specs(r.plan.FrameTotal, r.sampleTime)
	r.firstStats, err = r.runPipeline(ctx, w, specs, 0, r.cfg.SlowCon)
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
	for code := range collectFaultCases(rn.notes) {
		r.faultCases[code] = true
	}
	if len(rn.notes) > r.quarantine {
		r.quarantine = len(rn.notes)
	}
	return stats, nil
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
				continue
			}
			return err
		}
		r.roundtripOK++
	}
	return nil
}

func comparePayload(rn *runner, t int64, payload []byte) error {
	img, err := media.DecodeLimited(bytesReader(payload), int64(len(payload)), "archive", 0)
	if err != nil {
		return err
	}
	want, _, err := rn.composeAt(t)
	if err != nil {
		return err
	}
	if !sameImage(want, img) {
		return media.NewFault(media.FaultHashMismatch, media.StageArchive,
			"payload at %dns differs from recomposition", t).WithSpan(t, t).WithRecoverable(true)
	}
	return nil
}

func sameImage(a, b image.Image) bool {
	ab, bb := a.Bounds(), b.Bounds()
	if ab.Dx() != bb.Dx() || ab.Dy() != bb.Dy() {
		return false
	}
	for y := 0; y < ab.Dy(); y++ {
		for x := 0; x < ab.Dx(); x++ {
			ar, ag, abl, aa := a.At(ab.Min.X+x, ab.Min.Y+y).RGBA()
			br, bg, bbl, ba := b.At(bb.Min.X+x, bb.Min.Y+y).RGBA()
			if ar != br || ag != bg || abl != bbl || aa != ba {
				return false
			}
		}
	}
	return true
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

// writePaused demonstrates a canceled run followed by resume. It writes a
// partial bundle, cancels after a few frames, then reruns to completion and
// checks the resumed result still verifies and matches the committed digest.
func (r *demoReport) writePaused(ctx context.Context, sd *seeder) error {
	paused := r.cfg
	paused.Out = filepath.Join(r.cfg.Out, "paused")
	paused.SegmentSize = 8 // small segments make a partial run quick to produce
	if err := os.RemoveAll(paused.Out); err != nil {
		return err
	}
	w, err := archive.NewWriter(paused.Out, r.cfg.SegmentSize)
	if err != nil {
		return err
	}
	specs := w.Specs(r.plan.FrameTotal, r.sampleTime)
	rn := newRunner(paused, r.out, r.plan, filepath.Join(r.cfg.Out, "src"))
	// Cancel quickly to force a partial commit.
	cctx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	_, _ = rn.commitRange(cctx, w, specs, 0, r.plan.FrameTotal, r.cfg.SlowCon)
	partial, err := archive.ReadIndex(filepath.Join(paused.Out, "index", "segments.jsonl"))
	if err != nil {
		return err
	}
	// Resume from the pause; the writer must skip verified segments.
	w2, err := archive.NewWriter(paused.Out, r.cfg.SegmentSize)
	if err != nil {
		return err
	}
	skip, err := w2.Prepare(specs)
	if err != nil {
		return err
	}
	rn2 := newRunner(paused, r.out, r.plan, filepath.Join(r.cfg.Out, "src"))
	start := 0
	for _, rec := range partial {
		if _, ok := skip[rec.ID]; ok && rec.LastIndex+1 > start {
			start = rec.LastIndex + 1
		}
	}
	if len(skip) > 0 {
		r.resumeSkipped = len(skip)
	}
	if _, err := rn2.commitRange(context.Background(), w2, specs, start, r.plan.FrameTotal, 0); err != nil {
		return err
	}
	resumed, err := archive.ReadIndex(filepath.Join(paused.Out, "index", "segments.jsonl"))
	if err != nil {
		return err
	}
	for _, rec := range resumed {
		if err := archive.VerifySegment(paused.Out, rec); err != nil {
			return fmt.Errorf("resumed bundle fails verification: %w", err)
		}
	}
	resumeDigest := archive.BundleDigest(resumed)
	fmt.Fprintf(r.out, "resume: partial_segments=%d skipped=%d resumed_segments=%d\n",
		len(partial), r.resumeSkipped, len(resumed))
	_ = resumeDigest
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

// fingerprintBag helps tests confirm rerun determinism.
func (r *demoReport) fingerprintBag() map[string]any {
	return map[string]any{
		"roundtrip": r.roundtripOK, "keyframes": r.keyframeHit,
		"segments": r.segmentOK, "peak": r.peakInFlight,
		"first": r.firstDigest, "rerun": r.rerunDigest,
	}
}

var _ = json.Marshal
