// Package align turns per-rendition tick streams into a single set of
// segment boundaries. Boundaries are integer 90 kHz ticks; the same logical
// segment across renditions may differ by at most one tick or the group is
// rejected.
package align

import (
	"fmt"
	"sort"

	"mediasync/internal/model"
)

// Rendition is one bitrate layer's view of the timeline. Boundaries are
// absolute tick positions where a segment starts; element 0 is always 0.
type Rendition struct {
	Name       string
	Bandwidth  uint32
	Timescale  int64
	Boundaries []int64
}

// Segment is an aligned, rendition-independent segment on the tick grid.
type Segment struct {
	Index     int   `json:"index"`
	StartTick int64 `json:"start_tick"`
	EndTick   int64 `json:"end_tick"`
}

// Skew reports the worst alignment deviation seen while building a plan.
type Skew struct {
	SegmentIndex int   `json:"segment_index"`
	MaxTicks     int64 `json:"max_ticks"`
}

// Plan is the accepted alignment result.
type Plan struct {
	Segments []Segment `json:"segments"`
	MaxSkew  Skew      `json:"max_skew"`
}

// MaxAllowedSkew is the largest permitted boundary deviation in ticks.
const MaxAllowedSkew int64 = 1

// boundaryTick is one rendition's boundary with its origin.
type boundaryTick struct {
	tick  int64
	track string
}

// Build aligns renditions. It requires:
//   - at least one rendition with at least one boundary,
//   - every rendition contributes the same number of boundaries,
//   - corresponding boundaries deviate by at most MaxAllowedSkew ticks.
//
// On failure the returned *model.Error carries the offending track and the
// boundary position.
func Build(renditions []Rendition) (*Plan, error) {
	if len(renditions) == 0 {
		return nil, model.NewError(model.ErrCodeAlignment, "", "", "no renditions to align")
	}
	n := len(renditions[0].Boundaries)
	if n == 0 {
		return nil, model.NewError(model.ErrCodeAlignment, "", renditions[0].Name,
			"rendition has no boundaries")
	}
	for _, r := range renditions {
		if len(r.Boundaries) != n {
			return nil, model.NewError(model.ErrCodeAlignment, "", r.Name,
				fmt.Sprintf("boundary count %d differs from reference %d",
					len(r.Boundaries), n))
		}
	}

	plan := &Plan{Segments: make([]Segment, 0, n-1)}
	for i := 0; i < n; i++ {
		group := make([]boundaryTick, 0, len(renditions))
		for _, r := range renditions {
			group = append(group, boundaryTick{tick: r.Boundaries[i], track: r.Name})
		}
		lo, hi := minMax(group)
		skew := hi - lo
		if skew > MaxAllowedSkew {
			return nil, alignmentError(i, group, lo, hi)
		}
		if skew > plan.MaxSkew.MaxTicks {
			plan.MaxSkew = Skew{SegmentIndex: i, MaxTicks: skew}
		}
		// Consensus boundary: the median tick, which stays within one tick
		// of every contributor and is fully deterministic.
		consensus := medianTick(group)
		if i > 0 {
			prev := &plan.Segments[len(plan.Segments)-1]
			prev.EndTick = consensus
			if prev.EndTick <= prev.StartTick {
				return nil, model.NewError(model.ErrCodeAlignment, "", group[0].track,
					fmt.Sprintf("segment %d has non-positive length", prev.Index))
			}
		}
		if i < n-1 {
			plan.Segments = append(plan.Segments, Segment{
				Index:     i,
				StartTick: consensus,
			})
		}
	}
	return plan, nil
}

// BoundariesFromEvents derives candidate segment boundaries by splitting a
// tick range [0, totalTicks] into segmentCount equal pieces. All arithmetic
// is integer; the final boundary is pinned to totalTicks so no drift
// accumulates.
func BoundariesFromEvents(events []model.Event, segmentCount int) ([]int64, int64) {
	var end int64
	for _, e := range events {
		if e.EndTick > end {
			end = e.EndTick
		}
	}
	if segmentCount <= 0 || end == 0 {
		return []int64{0}, end
	}
	bounds := make([]int64, 0, segmentCount+1)
	for i := 0; i <= segmentCount; i++ {
		if i == segmentCount {
			bounds = append(bounds, end)
			continue
		}
		// Exact rational split end*i/segmentCount, half away from zero.
		num := end * int64(i)
		tick := num / int64(segmentCount)
		if 2*(num%int64(segmentCount)) >= int64(segmentCount) {
			tick++
		}
		bounds = append(bounds, tick)
	}
	return bounds, end
}

func minMax(group []boundaryTick) (int64, int64) {
	lo, hi := group[0].tick, group[0].tick
	for _, b := range group[1:] {
		if b.tick < lo {
			lo = b.tick
		}
		if b.tick > hi {
			hi = b.tick
		}
	}
	return lo, hi
}

func medianTick(group []boundaryTick) int64 {
	cp := make([]int64, len(group))
	for i, b := range group {
		cp[i] = b.tick
	}
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	return cp[len(cp)/2]
}

func alignmentError(idx int, group []boundaryTick, lo, hi int64) error {
	sort.Slice(group, func(i, j int) bool {
		if group[i].tick != group[j].tick {
			return group[i].tick < group[j].tick
		}
		return group[i].track < group[j].track
	})
	detail := fmt.Sprintf("boundary[%d] skew %d ticks (lo=%d hi=%d) tracks:",
		idx, hi-lo, lo, hi)
	for _, b := range group {
		detail += fmt.Sprintf(" %s@%d", b.track, b.tick)
	}
	return model.NewError(model.ErrCodeAlignment, "", group[0].track, detail)
}
