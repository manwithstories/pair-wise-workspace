// Package align builds common segment boundaries across representations and
// maps timed events into those half-open windows, then serializes HLS
// manifests. Alignment is expressed in integer ticks; the deviation metric is
// the maximum tick distance between a rendition's segment boundaries and the
// canonical boundary list.
package align

import (
	"fmt"

	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/model"
)

// Segment is one canonical segment window, shared by every representation.
type Segment struct {
	Index int
	Start clock.Ticks
	End   clock.Ticks
}

// Duration returns the segment length in ticks.
func (s Segment) Duration() clock.Ticks { return s.End - s.Start }

// BuildSegments splits [0, count*duration) into count equal windows. It rejects
// non-positive geometry and any product that overflows ticks.
func BuildSegments(count int, duration clock.Ticks) ([]Segment, error) {
	if count <= 0 || duration <= 0 {
		return nil, fmt.Errorf("%w: %d segments of %d ticks", diag.ErrInvalid, count, duration)
	}
	segs := make([]Segment, count)
	var start clock.Ticks
	for i := 0; i < count; i++ {
		end, err := clock.AddChecked(start, duration)
		if err != nil {
			return nil, fmt.Errorf("segment %d: %w", i, err)
		}
		segs[i] = Segment{Index: i, Start: start, End: end}
		start = end
	}
	return segs, nil
}

// TotalDuration returns the end of the last segment.
func TotalDuration(segs []Segment) clock.Ticks {
	if len(segs) == 0 {
		return 0
	}
	return segs[len(segs)-1].End
}

// Assignment records which segment owns each event.
type Assignment struct {
	Segment int
	Event   model.Event
}

// Assign maps events to the segment whose half-open window [Start, End)
// contains the event start. Events starting at a boundary belong to the
// following segment. Events outside every window are reported as
// out_of_range with their source byte offset and are not assigned.
func Assign(events []model.Event, segs []Segment) ([]Assignment, []*diag.Error) {
	if len(segs) == 0 {
		return nil, nil
	}
	total := TotalDuration(segs)
	out := make([]Assignment, 0, len(events))
	var findings []*diag.Error
	for _, ev := range events {
		if !ev.Range.Valid() {
			findings = append(findings, diag.New("align.range", diag.KindRegression, ev.Track, ev.Offset, ev.Range, true, true, clock.ErrRegression))
			continue
		}
		if ev.Range.Start >= total {
			findings = append(findings, diag.New("align.range", diag.KindOutOfRange, ev.Track, ev.Offset, ev.Range, true, true, nil))
			continue
		}
		idx := segmentFor(segs, ev.Range.Start)
		if idx < 0 {
			findings = append(findings, diag.New("align.range", diag.KindOutOfRange, ev.Track, ev.Offset, ev.Range, true, true, nil))
			continue
		}
		out = append(out, Assignment{Segment: idx, Event: ev})
	}
	return out, findings
}

// segmentFor binary-searches the half-open segment containing t.
func segmentFor(segs []Segment, t clock.Ticks) int {
	lo, hi := 0, len(segs)-1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		switch {
		case t < segs[mid].Start:
			hi = mid - 1
		case t >= segs[mid].End:
			lo = mid + 1
		default:
			return segs[mid].Index
		}
	}
	return -1
}

// BoundaryDeviation returns the maximum absolute tick difference between a
// rendition's cumulative boundaries and the canonical list, provided the
// rendition has the same segment count. A structural mismatch returns an
// error rather than a number.
func BoundaryDeviation(canonical []Segment, rendition []clock.Ticks) (clock.Ticks, error) {
	if len(canonical) != len(rendition) {
		return 0, fmt.Errorf("segment count mismatch: canonical %d rendition %d", len(canonical), len(rendition))
	}
	var max clock.Ticks
	for i := range canonical {
		d := rendition[i] - canonical[i].End
		if d < 0 {
			d = -d
		}
		if d > max {
			max = d
		}
	}
	return max, nil
}

// EventCounts returns how many events each segment owns.
func EventCounts(assignments []Assignment, count int) []int {
	counts := make([]int, count)
	for _, a := range assignments {
		if a.Segment >= 0 && a.Segment < count {
			counts[a.Segment]++
		}
	}
	return counts
}
