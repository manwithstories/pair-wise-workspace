// Package timeline assembles multi-track edit decision lists: clip cut
// points, overlapping crossfade transitions and PTS monotonicity checks.
// All positions are computed on the rational mediatime base so audio cuts
// land within one 48 kHz sample.
package timeline

import (
	"fmt"

	"bcast/internal/fault"
	"bcast/internal/mediatime"
)

// Clip is one source range placed on a track.
type Clip struct {
	TrackID int
	Source  string
	In, Out mediatime.Time // cut points in source time
}

// Transition describes the overlap between two adjacent clips.
type Transition struct {
	Kind string // only "crossfade" is supported
	Dur  mediatime.Time
}

// Track is an ordered clip list with transitions between clips.
type Track struct {
	ID          int
	Kind        string // "audio" or "video"
	Clips       []Clip
	Transitions []Transition // len must be len(Clips)-1
}

// Timeline is the full edit decision list.
type Timeline struct {
	Tracks []Track
}

// Validate checks cut-point sanity and transition feasibility.
func (t *Timeline) Validate() error {
	for _, tr := range t.Tracks {
		if tr.Kind != "audio" && tr.Kind != "video" {
			return fault.New(fault.KindCorrupt, "timeline", tr.ID, -1,
				fmt.Sprintf("unknown track kind %q", tr.Kind))
		}
		if len(tr.Transitions) != 0 && len(tr.Transitions) != len(tr.Clips)-1 {
			return fault.New(fault.KindCorrupt, "timeline", tr.ID, -1,
				"transition count must be clip count minus one")
		}
		for i, c := range tr.Clips {
			if mediatime.Compare(c.In, c.Out) >= 0 {
				return fault.New(fault.KindCorrupt, "timeline", tr.ID, -1,
					fmt.Sprintf("clip %d has in >= out", i))
			}
		}
		for i, x := range tr.Transitions {
			if x.Kind != "crossfade" {
				return fault.New(fault.KindCorrupt, "timeline", tr.ID, -1,
					fmt.Sprintf("unsupported transition %q", x.Kind))
			}
			if mediatime.Compare(x.Dur, mediatime.T(0, mediatime.BaseMicro)) <= 0 {
				return fault.New(fault.KindCorrupt, "timeline", tr.ID, -1,
					fmt.Sprintf("transition %d has non-positive duration", i))
			}
			// The overlap must fit inside both adjacent clips.
			prev := tr.Clips[i].Out.Sub(tr.Clips[i].In)
			next := tr.Clips[i+1].Out.Sub(tr.Clips[i+1].In)
			if mediatime.Compare(x.Dur, prev) > 0 || mediatime.Compare(x.Dur, next) > 0 {
				return fault.New(fault.KindCorrupt, "timeline", tr.ID, -1,
					fmt.Sprintf("transition %d longer than adjacent clip", i))
			}
		}
	}
	return nil
}

// Segment is a sample-exact placement of one clip on the output timeline.
type Segment struct {
	TrackID, Clip    int
	SrcStart, SrcEnd int64 // source samples [start, end)
	DstStart, DstEnd int64 // destination samples [start, end)
	FadeIn, FadeOut  int64 // linear ramp lengths in samples
}

// AudioPlan converts an audio track into sample-exact segments at the given
// rate. Every cut is rounded to the nearest sample, so the placement error
// is at most half a sample per cut and one sample per segment boundary.
func (t *Timeline) AudioPlan(trackID int, rate int64) ([]Segment, error) {
	if err := t.Validate(); err != nil {
		return nil, err
	}
	for _, tr := range t.Tracks {
		if tr.ID != trackID || tr.Kind != "audio" {
			continue
		}
		var segs []Segment
		var dst int64
		for i, c := range tr.Clips {
			start := c.In.Samples(rate)
			end := c.Out.Samples(rate)
			seg := Segment{
				TrackID: tr.ID, Clip: i,
				SrcStart: start, SrcEnd: end,
				DstStart: dst, DstEnd: dst + (end - start),
			}
			if i > 0 {
				d := tr.Transitions[i-1].Dur.Samples(rate)
				seg.DstStart -= d
				seg.DstEnd -= d
				seg.FadeIn = d
				segs[len(segs)-1].FadeOut = d
			}
			dst = seg.DstEnd
			segs = append(segs, seg)
		}
		return segs, nil
	}
	return nil, fault.New(fault.KindCorrupt, "timeline", trackID, -1, "audio track not found")
}

// MixSegments renders segments onto one interleaved multi-channel buffer.
// Overlapping regions are summed with linear crossfade gains.
func MixSegments(src []float64, channels int, segs []Segment) []float64 {
	var total int64
	for _, s := range segs {
		if s.DstEnd > total {
			total = s.DstEnd
		}
	}
	out := make([]float64, total*int64(channels))
	for _, s := range segs {
		n := s.SrcEnd - s.SrcStart
		for i := int64(0); i < n; i++ {
			g := 1.0
			if s.FadeIn > 0 && i < s.FadeIn {
				g = float64(i) / float64(s.FadeIn)
			}
			if s.FadeOut > 0 && n-i <= s.FadeOut {
				if x := float64(n-i) / float64(s.FadeOut); x < g {
					g = x
				}
			}
			for ch := 0; ch < channels; ch++ {
				out[(s.DstStart+i)*int64(channels)+int64(ch)] +=
					src[(s.SrcStart+i)*int64(channels)+int64(ch)] * g
			}
		}
	}
	return out
}

// PTSChecker rejects non-monotonic presentation timestamps per track so a
// broken upstream feed blocks the nodes that depend on it.
type PTSChecker struct {
	last map[int]int64
}

func NewPTSChecker() *PTSChecker { return &PTSChecker{last: make(map[int]int64)} }

func (c *PTSChecker) Check(track int, pts int64) error {
	if prev, ok := c.last[track]; ok && pts < prev {
		return fault.New(fault.KindNonMonotonicPTS, "timeline", track, -1,
			fmt.Sprintf("pts moved backwards: %d < %d", pts, prev))
	}
	c.last[track] = pts
	return nil
}
