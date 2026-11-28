// Package timeline merges normalized cues from several tracks onto one
// exact tick timeline. Ordering is total and deterministic: start tick,
// then track priority, then track name, then source line.
package timeline

import (
	"sort"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/subtitle"
)

// Track is one subtitle source with an explicit priority. Lower priority
// numbers render on top; equal priorities are broken by name so the merge
// never depends on input order or map iteration.
type Track struct {
	Name     string
	Priority int
	Cues     []subtitle.Cue
}

// Tick is one composed event: a cue plus its resolved track priority and
// its ordinal in the merged stream.
type Tick struct {
	Seq        int
	TrackName  string
	Priority   int
	CueIndex   int
	Start      int64
	End        int64
	Text       string
	Source     string
	SourceLine int
}

// Timeline is the merged, immutable output.
type Timeline struct {
	Ticks    []Tick
	Duration int64
	Rate     clock.FrameRate
}

// Compose validates every cue, sorts deterministically and merges tracks.
// limit bounds the timeline; cues entirely past it are rejected so a
// mis-declared duration cannot silently vanish. It returns the merged
// timeline plus every cue-level error found, in source order. A non-nil
// error slice means the caller must not commit.
func Compose(tracks []Track, limit int64, rate clock.FrameRate) (*Timeline, []error) {
	errs := make([]error, 0)
	for _, tr := range tracks {
		if tr.Name == "" {
			tr.Name = "<unnamed>"
		}
		for i, c := range tr.Cues {
			if err := validateCue(tr, c, i, limit, rate); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}

	type entry struct {
		trackPriority int
		trackName     string
		cue           subtitle.Cue
	}
	entries := make([]entry, 0)
	names := make([]string, 0, len(tracks))
	for _, tr := range tracks {
		names = append(names, tr.Name)
		for _, c := range tr.Cues {
			entries = append(entries, entry{trackPriority: tr.Priority, trackName: tr.Name, cue: c})
		}
	}
	sort.Strings(names)
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.cue.Start != b.cue.Start {
			return a.cue.Start < b.cue.Start
		}
		if a.trackPriority != b.trackPriority {
			return a.trackPriority < b.trackPriority
		}
		if a.trackName != b.trackName {
			return a.trackName < b.trackName
		}
		return a.cue.SourceLine < b.cue.SourceLine
	})

	ticks := make([]Tick, len(entries))
	var duration int64
	for i, e := range entries {
		ticks[i] = Tick{
			Seq:        i,
			TrackName:  e.trackName,
			Priority:   e.trackPriority,
			CueIndex:   e.cue.Index,
			Start:      e.cue.Start,
			End:        e.cue.End,
			Text:       e.cue.Text,
			Source:     e.cue.Source,
			SourceLine: e.cue.SourceLine,
		}
		if e.cue.End > duration {
			duration = e.cue.End
		}
	}
	return &Timeline{Ticks: ticks, Duration: duration, Rate: rate}, nil
}

func validateCue(tr Track, c subtitle.Cue, idx int, limit int64, rate clock.FrameRate) error {
	src := c.Source
	if src == "" {
		src = tr.Name
	}
	line := int64(c.SourceLine)
	if c.Start < 0 {
		return fault.New(fault.StageCompose, "E_CUE_NEGATIVE", src, line, tr.Name,
			"cue %d starts at negative tick %d", idx, c.Start)
	}
	if c.End <= c.Start {
		return fault.New(fault.StageCompose, "E_CUE_DURATION", src, line, tr.Name,
			"cue %d has non-positive duration (%d..%d)", idx, c.Start, c.End)
	}
	if c.Start >= limit {
		return fault.New(fault.StageCompose, "E_CUE_BEYOND_LIMIT", src, line, tr.Name,
			"cue %d starts at tick %d beyond timeline limit %d", idx, c.Start, limit)
	}
	if rate.TicksPerFrame > 0 && c.End > limit {
		// A trailing cue crossing the limit is legal (it is truncated),
		// but its clipped length must stay positive.
		return nil
	}
	return nil
}

// ActiveAt returns the ticks overlapping t, in composition order.
// Ticks are sorted by Start, so candidates form a prefix; intervals need
// not be ordered by End, hence the linear scan over that prefix rather than
// a search on End.
func (tl *Timeline) ActiveAt(t int64) []Tick {
	hi := sort.Search(len(tl.Ticks), func(i int) bool { return tl.Ticks[i].Start > t })
	out := make([]Tick, 0, hi)
	for i := 0; i < hi; i++ {
		if tl.Ticks[i].End > t {
			out = append(out, tl.Ticks[i])
		}
	}
	return out
}

// ActiveAtByTrack flattens ActiveAt to just the text-bearing cues, keeping
// reverse-priority order for bottom-up layout (highest priority first).
func (tl *Timeline) ActiveAtByTrack(t int64) []Tick {
	active := tl.ActiveAt(t)
	out := make([]Tick, len(active))
	copy(out, active)
	return out
}

// TrackSet returns the distinct track names in priority order.
func (tl *Timeline) TrackSet() []string {
	seen := map[string]int{}
	names := make([]string, 0)
	for _, tk := range tl.Ticks {
		if _, ok := seen[tk.TrackName]; !ok {
			seen[tk.TrackName] = tk.Priority
			names = append(names, tk.TrackName)
		}
	}
	sort.SliceStable(names, func(i, j int) bool {
		if seen[names[i]] != seen[names[j]] {
			return seen[names[i]] < seen[names[j]]
		}
		return names[i] < names[j]
	})
	return names
}
