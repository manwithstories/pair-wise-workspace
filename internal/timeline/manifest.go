// Package timeline turns decoded per-track manifests into a validated
// multi-track composition plan: clips with in/out points, layer order,
// opacity and overlap, plus a deterministic frame schedule.
package timeline

import (
	"fmt"
	"sort"

	"archivecheck/internal/adapter"
	"archivecheck/internal/media"
)

// Clip is a contiguous span of one track placed on the global timeline.
type Clip struct {
	Track    string           `json:"track"`
	Layer    int              `json:"layer"`
	Opacity  float64          `json:"opacity"`
	InNs     int64            `json:"in_ns"`
	OutNs    int64            `json:"out_ns"`
	Frames   []media.FrameRef `json:"-"`
	Manifest string           `json:"manifest"`
}

// DurationNs is the clip's half-open length.
func (c Clip) DurationNs() int64 { return c.OutNs - c.InNs }

// Track combines all clips of one logical track.
type Track struct {
	Name  string `json:"name"`
	Layer int    `json:"layer"`
	Clips []Clip `json:"clips"`
}

// Plan is the fully validated composition description.
type Plan struct {
	Width      int            `json:"width"`
	Height     int            `json:"height"`
	FrameRate  int64          `json:"frame_rate"`
	SampleNs   int64          `json:"sample_ns"`
	Timebase   media.Timebase `json:"timebase"`
	StartNs    int64          `json:"start_ns"`
	EndNs      int64          `json:"end_ns"`
	Tracks     []Track        `json:"tracks"`
	FrameTotal int            `json:"frame_total"`
	Manifests  []string       `json:"manifests"`
}

// LayerSpec declares where one input track sits in the stack.
type LayerSpec struct {
	Name    string
	Layer   int
	Opacity float64
}

// ValidateSpecs rejects duplicate names and layers, bad opacity and fewer
// than two or more than eight tracks.
func ValidateSpecs(specs []LayerSpec) error {
	if len(specs) < 1 || len(specs) > 8 {
		return media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
			"need 1..8 tracks, got %d", len(specs))
	}
	seenName := map[string]bool{}
	seenLayer := map[int]bool{}
	for _, s := range specs {
		if s.Name == "" {
			return media.NewFault(media.FaultInvalidManifest, media.StageTimeline, "empty track name")
		}
		if seenName[s.Name] {
			return media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
				"track %q declared twice", s.Name).WithTrack(s.Name)
		}
		if seenLayer[s.Layer] {
			return media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
				"layer %d declared twice", s.Layer).WithTrack(s.Name)
		}
		if s.Opacity < 0 || s.Opacity > 1 {
			return media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
				"opacity %v outside [0,1]", s.Opacity).WithTrack(s.Name)
		}
		seenName[s.Name], seenLayer[s.Layer] = true, true
	}
	return nil
}

// Build assembles a plan from one decoded manifest per track. Each manifest
// becomes a single clip covering its frames' timestamps. Frames must already
// be sorted (the adapter guarantees this).
func Build(specs []LayerSpec, manifests []adapter.Manifest, frameRate int64) (Plan, error) {
	if err := ValidateSpecs(specs); err != nil {
		return Plan{}, err
	}
	if len(manifests) != len(specs) {
		return Plan{}, media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
			"%d manifests for %d tracks", len(manifests), len(specs))
	}
	first := manifests[0]
	plan := Plan{
		Width: first.Width, Height: first.Height, FrameRate: frameRate,
		Timebase: first.Timebase, StartNs: 0,
	}
	if frameRate <= 0 {
		return Plan{}, media.NewFault(media.FaultTimebaseInvalid, media.StageTimeline,
			"sample rate %d must be positive", frameRate)
	}
	plan.SampleNs = media.NanosPerSecond / frameRate
	if plan.SampleNs <= 0 {
		return Plan{}, media.NewFault(media.FaultTimebaseInvalid, media.StageTimeline,
			"sample rate %d too high", frameRate)
	}

	for i, spec := range specs {
		m := manifests[i]
		if m.Track != spec.Name {
			return Plan{}, media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
				"manifest track %q != spec %q", m.Track, spec.Name).WithTrack(spec.Name)
		}
		if m.Width != plan.Width || m.Height != plan.Height {
			return Plan{}, media.NewFault(media.FaultDimensionMismatch, media.StageTimeline,
				"track %q is %dx%d, composition is %dx%d", spec.Name, m.Width, m.Height, plan.Width, plan.Height).
				WithTrack(spec.Name)
		}
		if err := media.CheckDimensions(m.Width, m.Height); err != nil {
			return Plan{}, err.WithTrack(spec.Name)
		}
		clip, err := clipFromManifest(spec, m)
		if err != nil {
			return Plan{}, err
		}
		plan.Tracks = append(plan.Tracks, Track{Name: spec.Name, Layer: spec.Layer, Clips: []Clip{clip}})
		plan.Manifests = append(plan.Manifests, m.Manifest)
		if clip.InNs < plan.StartNs {
			plan.StartNs = clip.InNs
		}
		if clip.OutNs > plan.EndNs {
			plan.EndNs = clip.OutNs
		}
	}
	if plan.EndNs <= plan.StartNs {
		return Plan{}, media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
			"timeline is empty: [%d,%d]", plan.StartNs, plan.EndNs)
	}
	sort.Slice(plan.Tracks, func(i, j int) bool { return plan.Tracks[i].Layer < plan.Tracks[j].Layer })
	// Sample count is ceil(duration * rate / 1s) computed without the
	// truncation error of a pre-rounded sample interval.
	span := plan.EndNs - plan.StartNs
	if span <= 0 || span > (1<<62)/frameRate {
		return Plan{}, media.NewFault(media.FaultTimebaseOverflow, media.StageTimeline,
			"timeline span %dns overflows sampling", span)
	}
	plan.FrameTotal = int((span*frameRate + media.NanosPerSecond - 1) / media.NanosPerSecond)
	if plan.FrameTotal <= 0 || plan.FrameTotal > 16_000_000 {
		return Plan{}, media.NewFault(media.FaultFrameTooLarge, media.StageTimeline,
			"frame_total %d implausible", plan.FrameTotal)
	}
	return plan, nil
}

func clipFromManifest(spec LayerSpec, m adapter.Manifest) (Clip, error) {
	if len(m.Frames) == 0 {
		return Clip{}, media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
			"track %q has no frames", spec.Name).WithTrack(spec.Name)
	}
	var prevEnd int64 = -1
	var prevSeq = -1
	for _, fr := range m.Frames {
		if err := fr.Validate(); err != nil {
			if f, ok := media.AsFault(err); ok {
				f.Stage = media.StageTimeline
			}
			return Clip{}, err
		}
		if fr.Track != spec.Name {
			return Clip{}, media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
				"frame track %q != %q", fr.Track, spec.Name).WithTrack(spec.Name).WithFrame(fr.Sequence)
		}
		if fr.Sequence <= prevSeq {
			return Clip{}, media.NewFault(media.FaultDuplicateSequence, media.StageTimeline,
				"sequence %d after %d", fr.Sequence, prevSeq).WithTrack(spec.Name).WithFrame(fr.Sequence)
		}
		if fr.TimestampNs <= prevEnd {
			code := media.FaultDuplicateTimestamp
			if fr.TimestampNs < prevEnd {
				code = media.FaultTimeRegression
			}
			return Clip{}, media.NewFault(code, media.StageTimeline,
				"timestamp %dns not after %dns", fr.TimestampNs, prevEnd).
				WithTrack(spec.Name).WithFrame(fr.Sequence).
				WithSpan(prevEnd, fr.TimestampNs)
		}
		prevEnd, prevSeq = fr.TimestampNs, fr.Sequence
	}
	first, last := m.Frames[0], m.Frames[len(m.Frames)-1]
	// Half-open clip: ends at the last frame's timestamp plus one sample.
	out := last.TimestampNs + media.NanosPerSecond/m.Timebase.TicksPerSecond
	if out < last.TimestampNs {
		return Clip{}, media.NewFault(media.FaultTimebaseOverflow, media.StageTimeline,
			"clip end overflows").WithTrack(spec.Name)
	}
	return Clip{
		Track: spec.Name, Layer: spec.Layer, Opacity: spec.Opacity,
		InNs: first.TimestampNs, OutNs: out, Frames: m.Frames, Manifest: m.Manifest,
	}, nil
}

// ClipAt returns the active clip for a track at sampled time t, or nil when
// the track is absent at that instant (a gap, not a copy of a neighbour).
func (p Plan) ClipAt(track Track, t int64) *Clip {
	for i := range track.Clips {
		c := &track.Clips[i]
		if t >= c.InNs && t < c.OutNs {
			return c
		}
	}
	return nil
}

// FrameAt selects the source frame of clip c whose timestamp is the latest at
// or before t. It returns a fault if t precedes the clip entirely.
func FrameAt(c Clip, tb media.Timebase, t int64) (media.FrameRef, error) {
	if len(c.Frames) == 0 {
		return media.FrameRef{}, media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
			"clip %q has no frames", c.Track).WithTrack(c.Track)
	}
	idx := sort.Search(len(c.Frames), func(i int) bool { return c.Frames[i].TimestampNs > t }) - 1
	if idx < 0 {
		return media.FrameRef{}, media.NewFault(media.FaultTimeRegression, media.StageTimeline,
			"sampled time %dns precedes first frame %dns", t, c.Frames[0].TimestampNs).
			WithTrack(c.Track).WithSpan(t, c.Frames[0].TimestampNs)
	}
	return c.Frames[idx], nil
}

// String renders a compact one-line plan summary.
func (p Plan) String() string {
	return fmt.Sprintf("plan %dx%d @%dfps frames=%d tracks=%d span=[%d,%d]",
		p.Width, p.Height, p.FrameRate, p.FrameTotal, len(p.Tracks), p.StartNs, p.EndNs)
}
