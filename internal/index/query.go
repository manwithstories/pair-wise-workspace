package index

import (
	"sort"

	"mediarc/internal/media"
)

// PrecedingKeyframe returns the nearest keyframe at or before tick t.
func (ix *Index) PrecedingKeyframe(t media.Ticks) (media.Keyframe, bool) {
	i := sort.Search(len(ix.Keyframes), func(i int) bool {
		return ix.Keyframes[i].Tick > t
	})
	if i == 0 {
		return media.Keyframe{}, false
	}
	return ix.Keyframes[i-1], true
}

// EventsInWindow returns located events whose tick lies in [from, to].
func (ix *Index) EventsInWindow(from, to media.Ticks) []media.Event {
	start := sort.Search(len(ix.Events), func(i int) bool {
		e := ix.Events[i]
		return !e.Located || e.Tick >= from
	})
	var out []media.Event
	for _, e := range ix.Events[start:] {
		if !e.Located || e.Tick > to {
			break
		}
		out = append(out, e)
	}
	return out
}

// LocatedEvents returns all located events in index order.
func (ix *Index) LocatedEvents() []media.Event {
	var out []media.Event
	for _, e := range ix.Events {
		if e.Located {
			out = append(out, e)
		}
	}
	return out
}
