// Package barrier coordinates the shared commit watermark across tracks.
// The watermark may only advance once every active track's frontier has
// passed the candidate point plus that track's allowed lateness. Events
// arriving behind the watermark are diverted to a quarantine record instead
// of being committed out of order.
package barrier

import (
	"sort"

	"fieldpost/internal/timeline"
)

// Event is a timed item submitted against the watermark.
type Event struct {
	TimeNs int64
	Value  any
	order  int
}

type track struct {
	latenessNs int64
	frontier   int64
	seen       bool
	active     bool
}

// Barrier tracks per-track frontiers and the shared watermark.
type Barrier struct {
	tracks     map[string]*track
	watermark  int64
	hasWater   bool
	pending    []Event
	committed  []Event
	Quarantine []Event
	counter    int
}

// New returns an empty barrier.
func New() *Barrier {
	return &Barrier{tracks: make(map[string]*track)}
}

// Register adds a track with its allowed lateness in nanoseconds.
func (b *Barrier) Register(id string, latenessNs int64) {
	b.tracks[id] = &track{latenessNs: latenessNs, active: true}
}

// Advance moves one track's frontier to mediaNs (monotonic per track) and
// recomputes the shared watermark: the minimum of frontier-lateness across
// active tracks that have reported. The watermark never moves backwards.
func (b *Barrier) Advance(id string, mediaNs int64) {
	t, ok := b.tracks[id]
	if !ok {
		return
	}
	if !t.seen || mediaNs > t.frontier {
		t.frontier = mediaNs
		t.seen = true
	}
	b.recompute()
}

// Deactivate marks a track ended; it no longer holds the watermark back.
func (b *Barrier) Deactivate(id string) {
	if t, ok := b.tracks[id]; ok {
		t.active = false
	}
	b.recompute()
}

func (b *Barrier) recompute() {
	var min int64
	found := false
	for _, t := range b.tracks {
		if !t.active || !t.seen {
			continue
		}
		cand := t.frontier - t.latenessNs
		if !found || cand < min {
			min = cand
			found = true
		}
	}
	if !found {
		return
	}
	// Every active track must have reported before the watermark can move.
	for _, t := range b.tracks {
		if t.active && !t.seen {
			return
		}
	}
	if !b.hasWater || min > b.watermark {
		b.watermark = min
		b.hasWater = true
	}
	b.promote()
}

// Watermark returns the current shared commit watermark in nanoseconds.
func (b *Barrier) Watermark() int64 { return b.watermark }

// SubmitEvent offers an event at timeNs. Events at or behind the watermark
// are quarantined (ErrLateEvent semantics); later events stay pending until
// the watermark passes them.
func (b *Barrier) SubmitEvent(timeNs int64, v any) {
	ev := Event{TimeNs: timeNs, Value: v, order: b.counter}
	b.counter++
	if b.hasWater && timeNs <= b.watermark {
		b.Quarantine = append(b.Quarantine, ev)
		return
	}
	b.pending = append(b.pending, ev)
	b.promote()
}

func (b *Barrier) promote() {
	if !b.hasWater {
		return
	}
	kept := b.pending[:0]
	for _, ev := range b.pending {
		if ev.TimeNs <= b.watermark {
			b.committed = append(b.committed, ev)
		} else {
			kept = append(kept, ev)
		}
	}
	b.pending = kept
}

// DrainCommitted returns newly committed events in (time, arrival) order.
func (b *Barrier) DrainCommitted() []Event {
	out := b.committed
	b.committed = nil
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].TimeNs != out[j].TimeNs {
			return out[i].TimeNs < out[j].TimeNs
		}
		return out[i].order < out[j].order
	})
	return out
}

// Flush commits all remaining pending events (end of capture).
func (b *Barrier) Flush() []Event {
	b.committed = append(b.committed, b.pending...)
	b.pending = nil
	return b.DrainCommitted()
}

// Pending reports how many events wait on the watermark.
func (b *Barrier) Pending() int { return len(b.pending) }

// ErrLate is the quarantine marker from the unified error model.
var ErrLate = timeline.ErrLateEvent
