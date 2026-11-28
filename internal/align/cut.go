package align

import "relaycheck/internal/clock"

// Cut is a committed common cut point on the program timeline.
type Cut struct {
	Index int
	Time  clock.Rational
	Gap   bool // true when committed without keyframes after the wait expired
}

// Decider commits common cut points. A candidate cut commits only after
// every rendition's watermark has reached it AND every rendition presented a
// keyframe at the candidate time. If any keyframe is still missing when the
// common watermark passes candidate+target (i.e. the segment has waited
// twice the target duration), the cut commits as a GAP with a discontinuity
// on all renditions.
type Decider struct {
	target    clock.Rational
	wm        *Watermarks
	names     []string
	keyframes map[string]map[int64]bool // rendition -> frame index -> seen
	frameDur  clock.Rational
	next      int // next candidate index
	cuts      []Cut
	gaps      int
}

// NewDecider builds a decider. target is the segment target duration in
// program seconds; frameDur converts keyframe frame indices to program time.
func NewDecider(target, frameDur clock.Rational, wm *Watermarks, names ...string) *Decider {
	return &Decider{
		target:    target,
		wm:        wm,
		names:     append([]string(nil), names...),
		keyframes: make(map[string]map[int64]bool, len(names)),
		frameDur:  frameDur,
	}
}

// candidateTime returns the program time of candidate i (1-based segments).
func (d *Decider) candidateTime(i int) clock.Rational {
	return d.target.Mul(clock.R(int64(i+1), 1))
}

// ObserveKeyframe records a keyframe for a rendition at an absolute frame
// index.
func (d *Decider) ObserveKeyframe(name string, frame int64) {
	m := d.keyframes[name]
	if m == nil {
		m = make(map[int64]bool)
		d.keyframes[name] = m
	}
	m[frame] = true
}

// keyframeAt reports whether a rendition presented a keyframe exactly at the
// candidate time.
func (d *Decider) keyframeAt(name string, t clock.Rational) bool {
	// frame = t / frameDur; must be integral.
	q := t.Mul(clock.R(d.frameDur.Den, d.frameDur.Num))
	if q.Den != 1 {
		return false
	}
	return d.keyframes[name][q.Num]
}

// KeyframeAt exposes keyframe presence at a committed cut for auditing.
func (d *Decider) KeyframeAt(name string, t clock.Rational) bool { return d.keyframeAt(name, t) }

// TryCommit commits every candidate whose conditions are met, in order, and
// returns the newly committed cuts.
func (d *Decider) TryCommit() []Cut {
	var out []Cut
	for {
		min, ok := d.wm.Min()
		if !ok {
			break
		}
		tc := d.candidateTime(d.next)
		if min.Cmp(tc) < 0 {
			break
		}
		allKF := true
		for _, n := range d.names {
			if !d.keyframeAt(n, tc) {
				allKF = false
				break
			}
		}
		if allKF {
			out = append(out, d.commit(tc, false))
			continue
		}
		// Wait until the segment has lasted twice the target duration
		// (segment start tc-target, deadline tc+target), then GAP.
		deadline := tc.Add(d.target)
		if min.Cmp(deadline) >= 0 {
			out = append(out, d.commit(tc, true))
			continue
		}
		break
	}
	return out
}

func (d *Decider) commit(t clock.Rational, gap bool) Cut {
	c := Cut{Index: d.next, Time: t, Gap: gap}
	d.cuts = append(d.cuts, c)
	if gap {
		d.gaps++
	}
	d.next++
	return c
}

// Cuts returns all committed cuts in order.
func (d *Decider) Cuts() []Cut { return append([]Cut(nil), d.cuts...) }

// Gaps returns the number of GAP cuts committed.
func (d *Decider) Gaps() int { return d.gaps }

// NextIndex returns the index the next committed cut will have.
func (d *Decider) NextIndex() int { return d.next }
