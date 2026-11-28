package timeline

import (
	"sort"

	"relay/internal/clock"
)

// TimedFrame is an observed frame with its PTS pre-converted to
// milliseconds, used by the window selector.
type TimedFrame struct {
	Ref    clock.FrameRef
	PTSMS  int64
	Digest string
}

// Window is one track's ordered history of frames on the millisecond
// timeline. Selectors are pure functions over this slice, which makes the
// hold-window boundary rules independently testable.
type Window struct {
	Track  string
	HoldMS int64
	frames []TimedFrame
}

// NewWindow builds an empty window bound to a hold duration.
func NewWindow(track string, holdMS int64) *Window {
	return &Window{Track: track, HoldMS: holdMS}
}

// Add inserts a frame; input need not arrive sorted, but duplicate PTS
// values for the same track are rejected as ordering faults.
func (w *Window) Add(f TimedFrame) error {
	for _, ex := range w.frames {
		if ex.PTSMS == f.PTSMS {
			return clock.NewError(f.Ref, clock.PhaseTimeline, -1, clock.KindOrder,
				"duplicate pts_ms %d on track %s", f.PTSMS, w.Track)
		}
	}
	w.frames = append(w.frames, f)
	sort.Slice(w.frames, func(i, j int) bool { return w.frames[i].PTSMS < w.frames[j].PTSMS })
	return nil
}

// Len reports how many frames the window holds.
func (w *Window) Len() int { return len(w.frames) }

// SelectAt returns the newest frame at or before targetMS.
//
// Boundary semantics, applied in order:
//   - no frame at or before targetMS -> KindMissing;
//   - age == HoldMS is INSIDE the window (inclusive boundary);
//   - age > HoldMS -> KindHold, and the offending frame's age is reported.
func (w *Window) SelectAt(targetMS int64) (TimedFrame, bool, error) {
	idx := sort.Search(len(w.frames), func(i int) bool {
		return w.frames[i].PTSMS > targetMS
	}) - 1
	if idx < 0 {
		return TimedFrame{}, false, clock.NewError(
			clock.FrameRef{Track: w.Track}, clock.PhaseTimeline, -1, clock.KindMissing,
			"no frame at or before pts_ms=%d", targetMS)
	}
	f := w.frames[idx]
	age := targetMS - f.PTSMS
	if age > w.HoldMS {
		return f, false, clock.NewError(f.Ref, clock.PhaseTimeline, -1, clock.KindHold,
			"age %dms exceeds hold %dms at pts_ms=%d (frame pts_ms=%d)",
			age, w.HoldMS, targetMS, f.PTSMS)
	}
	return f, age > 0, nil
}

// HoldBoundary returns the millisecond timestamp at which the selected
// frame would expire: frame PTS + HoldMS, inclusive. It is a convenience
// for diagnostics and provenance records.
func (w *Window) HoldBoundary(f TimedFrame) int64 {
	return f.PTSMS + w.HoldMS
}

// SelectMulti runs SelectAt over several windows and fails closed: the
// first window that misses or exceeds hold aborts the whole output frame.
func SelectMulti(windows []*Window, targetMS int64) (map[string]TimedFrame, map[string]bool, error) {
	out := map[string]TimedFrame{}
	held := map[string]bool{}
	for _, w := range windows {
		f, isHeld, err := w.SelectAt(targetMS)
		if err != nil {
			return nil, nil, err
		}
		out[w.Track] = f
		held[w.Track] = isHeld
	}
	return out, held, nil
}

// CanonicalParams renders the numeric composition parameters that feed
// cache keys. The format is stable across processes: fields are emitted in
// declaration order with fixed-width integer encoding.
func CanonicalParams(canvasW, canvasH int, layers []LayerSpec) string {
	var b []byte
	b = appendInt(b, int64(canvasW))
	b = append(b, 'x')
	b = appendInt(b, int64(canvasH))
	ordered := append([]LayerSpec(nil), layers...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Z < ordered[j].Z })
	for _, l := range ordered {
		b = append(b, '|')
		b = append(b, l.Track...)
		b = append(b, ';')
		for _, v := range []int64{int64(l.Z), int64(l.X), int64(l.Y), int64(l.Width), int64(l.Height),
			int64(l.Crop.X0), int64(l.Crop.Y0), int64(l.Crop.X1), int64(l.Crop.Y1),
			int64(l.Opacity), l.HoldMS} {
			b = appendInt(b, v)
			b = append(b, ',')
		}
	}
	return string(b)
}

func appendInt(buf []byte, v int64) []byte {
	if v == 0 {
		return append(buf, '0')
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var tmp [20]byte
	i := len(tmp)
	for v > 0 {
		i--
		tmp[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		tmp[i] = '-'
	}
	return append(buf, tmp[i:]...)
}
