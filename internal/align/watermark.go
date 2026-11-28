// Package align consumes per-rendition watermarks and keyframe events and
// commits common cut points shared by every representation.
package align

import "relaycheck/internal/clock"

// Watermarks tracks the latest program-time each rendition has delivered.
// The common watermark is the minimum across all renditions: data below it
// has arrived everywhere.
type Watermarks struct {
	names  []string
	levels map[string]clock.Rational
	seen   map[string]bool
}

// NewWatermarks builds a tracker for the given rendition names.
func NewWatermarks(names ...string) *Watermarks {
	return &Watermarks{
		names:  append([]string(nil), names...),
		levels: make(map[string]clock.Rational, len(names)),
		seen:   make(map[string]bool, len(names)),
	}
}

// Update raises the watermark for a rendition.
func (w *Watermarks) Update(name string, t clock.Rational) {
	if cur, ok := w.levels[name]; !ok || t.Cmp(cur) > 0 {
		w.levels[name] = t
	}
	w.seen[name] = true
}

// Level returns the current watermark for a rendition.
func (w *Watermarks) Level(name string) clock.Rational { return w.levels[name] }

// Min returns the common watermark, and false until every rendition has
// reported at least once.
func (w *Watermarks) Min() (clock.Rational, bool) {
	for _, n := range w.names {
		if !w.seen[n] {
			return clock.Rational{}, false
		}
	}
	min := w.levels[w.names[0]]
	for _, n := range w.names[1:] {
		if l := w.levels[n]; l.Cmp(min) < 0 {
			min = l
		}
	}
	return min, true
}

// Names returns the rendition names in registration order.
func (w *Watermarks) Names() []string { return append([]string(nil), w.names...) }
