// Package analyze derives segments, silence ranges and content fingerprints
// from the normalized render.
//
// Segmentation uses a level threshold with hysteresis: a segment opens when
// the smoothed level rises above the high threshold and closes only when it
// falls below the low threshold, so a transient dip does not split a take.
// Every boundary is expressed in source sample frames taken from the render's
// per-frame source index; nothing is rounded to wall-clock milliseconds.
package analyze

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/clearliu/archivectl/internal/normalize"
)

// Config controls segmentation and fingerprints.
type Config struct {
	// Threshold is the linear peak level (0..1 of full scale) that opens a
	// segment.
	Threshold float64
	// Hysteresis is the fraction of Threshold a signal may fall to before the
	// segment is allowed to close.  Zero behaves as a fixed threshold.
	Hysteresis float64
	// MinSilenceFrames is the shortest run below the close level that counts
	// as a silence range rather than an intra-segment dip.
	MinSilenceFrames int
	// MinSegmentFrames drops segments shorter than this from the output.
	MinSegmentFrames int
	// Window is the smoothing window, in output frames.
	Window int
}

// DefaultConfig returns a profile-appropriate analysis configuration.
func DefaultConfig(rate uint32) Config {
	// 50 ms smoothing, 300 ms minimum silence.
	w := int(rate) * 50 / 1000
	if w < 1 {
		w = 1
	}
	ms := int(rate) * 300 / 1000
	return Config{Threshold: 0.02, Hysteresis: 0.5, MinSilenceFrames: ms, MinSegmentFrames: int(rate) / 10, Window: w}
}

// Segment is a half-open source-frame range classified as active audio.
type Segment struct {
	Index       int
	SourceStart int64
	SourceEnd   int64
	OutStart    int
	OutEnd      int
	Peak        float64
	Fingerprint string
}

// Silence is a half-open source-frame range classified as silence.
type Silence struct {
	SourceStart int64
	SourceEnd   int64
	Frames      int64
}

// Fingerprint summarises the whole render.
type Fingerprint struct {
	Algorithm string
	Hash      string
	Frames    int64
}

// Result is the analysis deliverable.
type Result struct {
	Rate         uint32
	Segments     []Segment
	Silences     []Silence
	Fingerprint  Fingerprint
	SourceFrames int64
	Threshold    float64
	CloseLevel   float64
}

// Analyze runs segmentation, silence detection and fingerprinting.
func Analyze(r *normalize.Result, cfg Config) (*Result, error) {
	if r == nil || len(r.Frames) == 0 {
		return nil, fmt.Errorf("analyze: render is empty")
	}
	if cfg.Threshold <= 0 || cfg.Threshold > 1 {
		return nil, fmt.Errorf("analyze: threshold %.4f outside (0,1]", cfg.Threshold)
	}
	if cfg.Hysteresis < 0 || cfg.Hysteresis >= 1 {
		return nil, fmt.Errorf("analyze: hysteresis %.3f outside [0,1)", cfg.Hysteresis)
	}
	closeLevel := cfg.Threshold * (1 - cfg.Hysteresis)
	win := cfg.Window
	if win < 1 {
		win = 1
	}
	scale := float64(int64(1) << (r.Bits - 1))

	// Per-frame normalized peak magnitude, then a centred moving average for
	// the smoothing window.
	peaks := make([]float64, len(r.Frames))
	for i, f := range r.Frames {
		var m int32
		for _, s := range f.Samples {
			v := s
			if v < 0 {
				v = -v
			}
			if v > m {
				m = v
			}
		}
		peaks[i] = float64(m) / scale
	}
	smoothed := movingAverage(peaks, win)

	type run struct {
		start int
		end   int
		peak  float64
	}
	var active []run
	open := -1
	for i, lvl := range smoothed {
		if open < 0 {
			if lvl >= cfg.Threshold {
				open = i
			}
			continue
		}
		if lvl < closeLevel {
			active = append(active, run{start: open, end: i, peak: maxIn(smoothed, open, i)})
			open = -1
		}
	}
	if open >= 0 {
		active = append(active, run{start: open, end: len(smoothed), peak: maxIn(smoothed, open, len(smoothed))})
	}
	// The smoothing window spreads energy past the true edges, so refine each
	// run back onto the raw envelope: the segment opens at the first frame
	// whose raw level reaches the close level and closes after the last such
	// frame.  This keeps boundaries on the real attack and decay while the
	// smoothed signal still drives hysteresis decisions.
	refined := active[:0]
	for _, a := range active {
		for a.start < a.end && peaks[a.start] < closeLevel {
			a.start++
		}
		for a.end > a.start && peaks[a.end-1] < closeLevel {
			a.end--
		}
		if a.end > a.start {
			a.peak = maxIn(peaks, a.start, a.end)
			refined = append(refined, a)
		}
	}
	active = refined

	res := &Result{
		Rate: r.Rate, SourceFrames: r.SourceFrames,
		Threshold: cfg.Threshold, CloseLevel: closeLevel,
	}

	// Merge intra-segment dips shorter than MinSilenceFrames into the segment
	// that precedes them, then keep segments at or above MinSegmentFrames.
	merged := active[:0]
	for _, a := range active {
		if len(merged) > 0 {
			prev := &merged[len(merged)-1]
			gap := a.start - prev.end
			if cfg.MinSilenceFrames > 0 && gap < cfg.MinSilenceFrames {
				prev.end = a.end
				if a.peak > prev.peak {
					prev.peak = a.peak
				}
				continue
			}
		}
		merged = append(merged, a)
	}

	segmentStarts := make([]int, 0, len(merged))
	for _, a := range merged {
		if cfg.MinSegmentFrames > 0 && a.end-a.start < cfg.MinSegmentFrames {
			continue
		}
		srcStart := r.Frames[a.start].SourceIndex
		srcEnd := r.Frames[a.end-1].SourceIndex + 1
		seg := Segment{
			Index:       len(res.Segments),
			SourceStart: srcStart,
			SourceEnd:   srcEnd,
			OutStart:    a.start,
			OutEnd:      a.end,
			Peak:        a.peak,
			Fingerprint: frameDigest(r, a.start, a.end),
		}
		res.Segments = append(res.Segments, seg)
		segmentStarts = append(segmentStarts, a.start)
	}

	// Silence ranges are the complement of the retained segments, in source
	// frames, plus the trailing region after the last segment.  Every range is
	// snapped to source frame indexes taken from the render.
	prevOut := 0
	prevSrcEnd := int64(0)
	for _, seg := range res.Segments {
		if seg.OutStart > prevOut {
			sil := sourceSpan(r, prevOut, seg.OutStart)
			if sil.end > prevSrcEnd {
				res.Silences = append(res.Silences, Silence{SourceStart: prevSrcEnd, SourceEnd: sil.end, Frames: sil.end - prevSrcEnd})
			}
		}
		prevOut = seg.OutEnd
		prevSrcEnd = seg.SourceEnd
	}
	if prevOut < len(r.Frames) {
		tailStart := r.Frames[prevOut].SourceIndex
		if tailStart < prevSrcEnd {
			tailStart = prevSrcEnd
		}
		if tailStart < r.SourceFrames {
			res.Silences = append(res.Silences, Silence{SourceStart: tailStart, SourceEnd: r.SourceFrames, Frames: r.SourceFrames - tailStart})
		}
	}

	res.Fingerprint = Fingerprint{
		Algorithm: "sha256-frame-index-v1",
		Hash:      finalFingerprint(res.Segments, r, cfg),
		Frames:    r.SourceFrames,
	}
	return res, nil
}

type span struct{ start, end int64 }

func sourceSpan(r *normalize.Result, outStart, outEnd int) span {
	if outStart >= len(r.Frames) {
		return span{r.SourceFrames, r.SourceFrames}
	}
	if outEnd > len(r.Frames) {
		outEnd = len(r.Frames)
	}
	s := r.Frames[outStart].SourceIndex
	e := r.Frames[outEnd-1].SourceIndex + 1
	return span{s, e}
}

func movingAverage(x []float64, win int) []float64 {
	if win <= 1 {
		return x
	}
	half := win / 2
	out := make([]float64, len(x))
	sum := 0.0
	lo, hi := 0, 0
	for i := range x {
		hiTarget := i + half + 1
		for hi < hiTarget && hi < len(x) {
			sum += x[hi]
			hi++
		}
		loTarget := i - half
		for lo < loTarget && lo < len(x) {
			sum -= x[lo]
			lo++
		}
		out[i] = sum / float64(hi-lo)
	}
	return out
}

func maxIn(x []float64, from, to int) float64 {
	m := 0.0
	for i := from; i < to && i < len(x); i++ {
		if x[i] > m {
			m = x[i]
		}
	}
	return m
}

// frameDigest hashes the samples of output frames [start,end) with their
// source indexes, giving each segment a stable content fingerprint.
func frameDigest(r *normalize.Result, start, end int) string {
	h := sha256.New()
	var b [12]byte
	for i := start; i < end && i < len(r.Frames); i++ {
		binary.LittleEndian.PutUint64(b[0:], uint64(r.Frames[i].SourceIndex))
		binary.LittleEndian.PutUint32(b[8:], uint32(len(r.Frames[i].Samples)))
		h.Write(b[:])
		var s [4]byte
		for _, v := range r.Frames[i].Samples {
			binary.LittleEndian.PutUint32(s[:], uint32(v))
			h.Write(s[:])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// finalFingerprint hashes the ordered segment fingerprints, their source
// bounds and the analysis parameters so identical inputs produce identical
// fingerprints and parameter changes are visible in the digest.
func finalFingerprint(segs []Segment, r *normalize.Result, cfg Config) string {
	h := sha256.New()
	fmt.Fprintf(h, "algo=sha256-frame-index-v1;rate=%d;src=%d;thr=%.6f;hyst=%.6f;win=%d\n",
		r.Rate, r.SourceFrames, cfg.Threshold, cfg.Hysteresis, cfg.Window)
	for _, s := range segs {
		fmt.Fprintf(h, "%d:%d:%d:%d\n", s.SourceStart, s.SourceEnd, s.OutStart, s.OutEnd)
		h.Write([]byte(s.Fingerprint))
		h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SortSilences orders silence ranges by start; shown for deterministic reports.
func (res *Result) SortSilences() {
	sort.SliceStable(res.Silences, func(i, j int) bool {
		return res.Silences[i].SourceStart < res.Silences[j].SourceStart
	})
}
