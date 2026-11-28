// Package timeline turns validated frame events into deterministic
// composition plans. Every numeric decision (scaling, opacity, hold
// windows) uses integer arithmetic with one fixed rounding rule so that
// reruns and resumed runs produce byte-identical output.
package timeline

import (
	"sort"

	"relay/internal/clock"
)
// MaxDim bounds canvas dimensions; mirrors source.MaxDimension without
// creating a dependency from timeline back to the input package.
const MaxDim = 4096

// LayerSpec describes one input track's placement on the output canvas.
type LayerSpec struct {
	Track   string
	Z       int    // stacking order; larger Z composites on top
	X, Y    int    // top-left anchor after scaling
	Width   int    // target width in output pixels; 0 keeps source width
	Height  int    // target height in output pixels; 0 keeps source height
	Crop    Rect   // source-space crop before scaling; zero Rect = full frame
	Opacity uint8  // 0..255, 255 fully opaque
	HoldMS  int64  // maximum time an old frame may be reused while missing
}

// Rect is a source-space integer crop rectangle.
type Rect struct {
	X0, Y0, X1, Y1 int
}

// Empty reports whether the crop rect carries no area.
func (r Rect) Empty() bool { return r.X1 <= r.X0 || r.Y1 <= r.Y0 }

// Plan is one output frame's fully resolved layer list plus diagnostics.
type Plan struct {
	Index    int64           // output frame index (0-based, contiguous)
	PTSMS    int64           // output timeline position in milliseconds
	CanvasW  int
	CanvasH  int
	Layers   []PlannedLayer
}

// PlannedLayer binds a layer spec to the concrete source frame selected
// for this output instant. Held frames are flagged so provenance records
// can distinguish fresh from reused content.
type PlannedLayer struct {
	Spec   LayerSpec
	Ref    clock.FrameRef
	Held   bool
	AgeMS  int64 // age of the frame relative to Plan.PTSMS (0 when fresh)
	Digest string
}

// Builder holds immutable output configuration and per-track selection
// state across output frames. Every observed frame is retained in an
// ordered per-track history so plans can be built after all inputs are
// ingested (or incrementally); selection picks the newest frame at or
// before the output instant via binary search.
type Builder struct {
	CanvasW int
	CanvasH int
	OutRate clock.Rate // output frame rate, e.g. 25/1
	Layers  []LayerSpec
	// history[track] is PTS-sorted observed frames.
	history map[string][]frameState
	nextOut int64
}

type frameState struct {
	ptsMS  int64
	ref    clock.FrameRef
	digest string
}

// NewBuilder validates layer configuration and returns an empty builder.
func NewBuilder(canvasW, canvasH int, outRate clock.Rate, layers []LayerSpec) (*Builder, error) {
	if canvasW <= 0 || canvasH <= 0 || canvasW > MaxDim || canvasH > MaxDim {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseTimeline, -1, clock.KindSize,
			"canvas %dx%d out of range 1..%d", canvasW, canvasH, MaxDim)
	}
	if !outRate.Valid() {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseTimeline, -1, clock.KindTimebase,
			"invalid output rate %d/%d", outRate.Num, outRate.Den)
	}
	if len(layers) == 0 {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseTimeline, -1, clock.KindMissing,
			"at least one layer required")
	}
	seen := map[string]bool{}
	for _, l := range layers {
		if l.Track == "" || seen[l.Track] {
			return nil, clock.NewError(clock.FrameRef{Track: l.Track}, clock.PhaseTimeline, -1,
				clock.KindPath, "duplicate or empty layer track %q", l.Track)
		}
		seen[l.Track] = true
		if l.Opacity == 0 || l.HoldMS < 0 {
			return nil, clock.NewError(clock.FrameRef{Track: l.Track}, clock.PhaseTimeline, -1,
				clock.KindSize, "layer %q opacity=%d hold=%d invalid", l.Track, l.Opacity, l.HoldMS)
		}
	}
	return &Builder{
		CanvasW: canvasW, CanvasH: canvasH, OutRate: outRate,
		Layers:  append([]LayerSpec(nil), layers...),
		history: map[string][]frameState{},
	}, nil
}

// Observe records that a validated source frame is available at its PTS.
// Frames may arrive in track order; PTS is converted once, in exact
// integer arithmetic, and monotonicity is enforced per track. All frames
// are retained so later BuildPlan calls can select by output instant.
func (b *Builder) Observe(ev FrameLike) error {
	ptsMS, err := clock.Millis(ev.PTS(), ev.Rate())
	if err != nil {
		return withRef(err, ev.Ref())
	}
	hist := b.history[ev.Ref().Track]
	if n := len(hist); n > 0 && ptsMS <= hist[n-1].ptsMS {
		return clock.NewError(ev.Ref(), clock.PhaseTimeline, -1, clock.KindOrder,
			"observed pts_ms %d not greater than previous %d", ptsMS, hist[n-1].ptsMS)
	}
	b.history[ev.Ref().Track] = append(hist, frameState{
		ptsMS: ptsMS, ref: ev.Ref(), digest: ev.Digest(),
	})
	return nil
}

// selectAt returns the newest observed frame on track at or before targetMS,
// enforcing the inclusive hold window.
func (b *Builder) selectAt(track string, targetMS, holdMS int64) (frameState, bool, error) {
	hist := b.history[track]
	idx := sort.Search(len(hist), func(i int) bool { return hist[i].ptsMS > targetMS }) - 1
	if idx < 0 {
		return frameState{}, false, clock.NewError(
			clock.FrameRef{Track: track}, clock.PhaseTimeline, -1, clock.KindMissing,
			"layer %q has no frame at or before pts_ms=%d", track, targetMS)
	}
	st := hist[idx]
	age := targetMS - st.ptsMS
	if age < 0 {
		return frameState{}, false, clock.NewError(st.ref, clock.PhaseTimeline, -1, clock.KindOrder,
			"frame pts_ms=%d is in the future relative to output %d", st.ptsMS, targetMS)
	}
	if age > holdMS {
		return frameState{}, false, clock.NewError(st.ref, clock.PhaseTimeline, -1, clock.KindHold,
			"layer %q gap age %dms exceeds hold window %dms at output pts_ms=%d",
			track, age, holdMS, targetMS)
	}
	return st, age > 0, nil
}

// FrameLike is the minimum surface timeline needs from a frame event.
type FrameLike interface {
	Ref() clock.FrameRef
	PTS() int64
	Rate() clock.Rate
	Digest() string
}

// BuildPlan resolves one output frame at output index idx. A track with
// no frame at or before the output instant may reuse its last frame only
// while age <= HoldMS; older gaps or never-seen tracks fail hard.
func (b *Builder) BuildPlan(idx int64) (*Plan, error) {
	ptsMS, err := clock.Millis(idx, b.OutRate)
	if err != nil {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseTimeline, -1, clock.KindOverflow,
			"output idx %d overflows ms conversion", idx)
	}
	plan := &Plan{Index: idx, PTSMS: ptsMS, CanvasW: b.CanvasW, CanvasH: b.CanvasH}
	ordered := append([]LayerSpec(nil), b.Layers...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Z < ordered[j].Z })
	for _, spec := range ordered {
		st, held, err := b.selectAt(spec.Track, ptsMS, spec.HoldMS)
		if err != nil {
			return nil, err
		}
		plan.Layers = append(plan.Layers, PlannedLayer{
			Spec: spec, Ref: st.ref, Held: held, AgeMS: ptsMS - st.ptsMS, Digest: st.digest,
		})
	}
	b.nextOut = idx + 1
	return plan, nil
}

// ScaleSize applies the fixed rounding rule to a source crop scaled into
// a target box. Zero target dimensions mean "keep source size".
func ScaleSize(srcW, srcH, dstW, dstH int) (int, int) {
	if dstW > 0 && dstH > 0 {
		return dstW, dstH
	}
	if dstW > 0 {
		h, ok := clock.HalfUp(int64(srcH)*int64(dstW), int64(srcW))
		if !ok {
			return dstW, srcH
		}
		return dstW, int(h)
	}
	if dstH > 0 {
		w, ok := clock.HalfUp(int64(srcW)*int64(dstH), int64(srcH))
		if !ok {
			return srcW, dstH
		}
		return int(w), dstH
	}
	return srcW, srcH
}

func withRef(err error, ref clock.FrameRef) error {
	if ce, ok := clock.AsError(err); ok {
		ce.Ref = ref
		return ce
	}
	return err
}
