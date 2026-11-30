package track

import "sort"

// FrameIndex is a sorted list of presentation ticks for one video track on
// the normalized timeline. Subtitle boundaries align against this list rather
// than against an assumed constant frame rate, which is what keeps variable
// frame rate material correct.
type FrameIndex struct {
	ticks []int64
}

// NewFrameIndex builds the index from unordered tick values.
func NewFrameIndex(ticks []int64) *FrameIndex {
	cp := append([]int64(nil), ticks...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	// Deduplicate while preserving order.
	out := cp[:0]
	var prev int64
	for i, t := range cp {
		if i > 0 && t == prev {
			continue
		}
		out = append(out, t)
		prev = t
	}
	return &FrameIndex{ticks: out}
}

// Len returns the number of frames.
func (f *FrameIndex) Len() int { return len(f.ticks) }

// Ticks returns the sorted ticks.
func (f *FrameIndex) Ticks() []int64 { return append([]int64(nil), f.ticks...) }

// Nearest returns the frame tick closest to t and the absolute distance.
func (f *FrameIndex) Nearest(t int64) (int64, int64, bool) {
	if len(f.ticks) == 0 {
		return 0, 0, false
	}
	i := sort.Search(len(f.ticks), func(i int) bool { return f.ticks[i] >= t })
	best := int64(-1)
	var bestDist int64
	consider := func(v int64) {
		d := v - t
		if d < 0 {
			d = -d
		}
		if best < 0 || d < bestDist {
			best, bestDist = v, d
		}
	}
	if i < len(f.ticks) {
		consider(f.ticks[i])
	}
	if i > 0 {
		consider(f.ticks[i-1])
	}
	return best, bestDist, true
}

// AlignToFrames snaps t onto the nearest frame when the distance stays within
// tol; otherwise it leaves t untouched. It reports the emitted tick, residual
// distance and whether a snap happened.
func (f *FrameIndex) AlignToFrames(t, tol int64) (int64, int64, bool) {
	at, dist, ok := f.Nearest(t)
	if !ok || dist > tol {
		return t, 0, false
	}
	return at, dist, at != t
}

// TypicalGap returns the median distance between consecutive frames, used to
// bound the alignment tolerance for variable-rate material.
func (f *FrameIndex) TypicalGap() int64 {
	if len(f.ticks) < 2 {
		return 0
	}
	gaps := make([]int64, 0, len(f.ticks)-1)
	for i := 1; i < len(f.ticks); i++ {
		gaps = append(gaps, f.ticks[i]-f.ticks[i-1])
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
	return gaps[len(gaps)/2]
}
