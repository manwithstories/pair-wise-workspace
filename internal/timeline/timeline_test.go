package timeline

import (
	"math"
	"strings"
	"testing"

	"relay/internal/clock"
)

type fakeFrame struct {
	ref    clock.FrameRef
	pts    int64
	rate   clock.Rate
	digest string
}

func (f fakeFrame) Ref() clock.FrameRef    { return f.ref }
func (f fakeFrame) PTS() int64             { return f.pts }
func (f fakeFrame) Rate() clock.Rate       { return f.rate }
func (f fakeFrame) Digest() string         { return f.digest }

func r25() clock.Rate { return clock.Rate{Num: 25, Den: 1} }

func sampleLayers() []LayerSpec {
	return []LayerSpec{
		{Track: "main", Z: 0, Width: 640, Height: 360, Opacity: 255, HoldMS: 120},
		{Track: "logo", Z: 2, X: 10, Y: 10, Width: 80, Height: 45, Opacity: 200, HoldMS: 2000},
	}
}

func TestBuildPlanFreshAndHeld(t *testing.T) {
	b, err := NewBuilder(640, 360, r25(), sampleLayers())
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range []string{"main", "logo"} {
		if err := b.Observe(fakeFrame{
			ref: clock.FrameRef{Node: "n1", Track: tr, Seq: 0}, pts: 0, rate: r25(), digest: "d0",
		}); err != nil {
			t.Fatal(err)
		}
	}
	// idx 3 at 25fps -> 120ms; main hold=120ms: age==hold is inside.
	p, err := b.BuildPlan(3)
	if err != nil {
		t.Fatalf("plan at 120ms: %v", err)
	}
	if p.PTSMS != 120 || len(p.Layers) != 2 {
		t.Fatalf("unexpected plan: %+v", p)
	}
	for _, l := range p.Layers {
		if !l.Held || l.AgeMS != 120 {
			t.Fatalf("layer %s should be held age 120, got held=%v age=%d", l.Spec.Track, l.Held, l.AgeMS)
		}
	}
	if p.Layers[0].Spec.Track != "main" || p.Layers[1].Spec.Track != "logo" {
		t.Fatal("layers must be ordered by Z")
	}
}

func TestBuildPlanHoldExceeded(t *testing.T) {
	b, _ := NewBuilder(640, 360, r25(), sampleLayers())
	b.Observe(fakeFrame{ref: clock.FrameRef{Track: "main", Seq: 0}, pts: 0, rate: r25(), digest: "d"})
	b.Observe(fakeFrame{ref: clock.FrameRef{Track: "logo", Seq: 0}, pts: 0, rate: r25(), digest: "d"})
	// idx 4 -> 160ms > main hold 120ms.
	_, err := b.BuildPlan(4)
	ce, ok := clock.AsError(err)
	if !ok || ce.Kind != clock.KindHold || ce.Ref.Track != "main" {
		t.Fatalf("want hold fault on main, got %v", err)
	}
}

func TestBuildPlanNeverSeen(t *testing.T) {
	b, _ := NewBuilder(640, 360, r25(), sampleLayers())
	b.Observe(fakeFrame{ref: clock.FrameRef{Track: "main", Seq: 0}, pts: 0, rate: r25(), digest: "d"})
	_, err := b.BuildPlan(0)
	if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindMissing || ce.Ref.Track != "logo" {
		t.Fatalf("want missing logo, got %v", err)
	}
}

func TestObserveMonotonic(t *testing.T) {
	b, _ := NewBuilder(640, 360, r25(), sampleLayers())
	f0 := fakeFrame{ref: clock.FrameRef{Track: "main", Seq: 0}, pts: 1, rate: r25()}
	f1 := fakeFrame{ref: clock.FrameRef{Track: "main", Seq: 1}, pts: 1, rate: r25()} // equal pts ms
	if err := b.Observe(f0); err != nil {
		t.Fatal(err)
	}
	if err := b.Observe(f1); err == nil {
		t.Fatal("equal PTS must be rejected")
	}
}

func TestNewBuilderValidation(t *testing.T) {
	if _, err := NewBuilder(0, 360, r25(), sampleLayers()); err == nil {
		t.Fatal("zero canvas width must fail")
	}
	bad := []LayerSpec{{Track: "main", Opacity: 0, HoldMS: 10}}
	if _, err := NewBuilder(640, 360, r25(), bad); err == nil {
		t.Fatal("zero opacity must fail")
	}
	dup := append(sampleLayers(), LayerSpec{Track: "main", Opacity: 255})
	if _, err := NewBuilder(640, 360, r25(), dup); err == nil {
		t.Fatal("duplicate track must fail")
	}
}

func TestScaleSizeRounding(t *testing.T) {
	// 3-wide source scaled to width 2: height 1 -> HalfUp(2,3)=1
	if w, h := ScaleSize(3, 1, 2, 0); w != 2 || h != 1 {
		t.Fatalf("(3,1)->w2 got %dx%d", w, h)
	}
	// Explicit box wins.
	if w, h := ScaleSize(100, 100, 80, 60); w != 80 || h != 60 {
		t.Fatalf("explicit box got %dx%d", w, h)
	}
	// Zero/zero keeps source.
	if w, h := ScaleSize(7, 9, 0, 0); w != 7 || h != 9 {
		t.Fatalf("keep-size got %dx%d", w, h)
	}
}

func TestWindowSelectBoundaries(t *testing.T) {
	w := NewWindow("main", 100)
	w.Add(TimedFrame{Ref: clock.FrameRef{Track: "main", Seq: 0}, PTSMS: 0})
	w.Add(TimedFrame{Ref: clock.FrameRef{Track: "main", Seq: 1}, PTSMS: 1000})

	if _, _, err := w.SelectAt(-1); err == nil {
		t.Fatal("target before first frame must miss")
	}
	f, held, err := w.SelectAt(50) // age 50 <= hold 100, reused so held
	if err != nil || !held || f.Ref.Seq != 0 {
		t.Fatalf("reused select: %v held=%v f=%+v", err, held, f)
	}
	f, held, err = w.SelectAt(100) // age == hold: inclusive inside
	if err != nil || !held || f.Ref.Seq != 0 {
		t.Fatalf("inclusive boundary failed: %v held=%v f=%+v", err, held, f)
	}
	if _, _, err = w.SelectAt(101); err == nil {
		t.Fatal("age 101 > hold 100 must fail")
	} else if ce, _ := clock.AsError(err); ce.Kind != clock.KindHold {
		t.Fatalf("want hold fault, got %v", err)
	}
	// At 1000 the newer frame is selected fresh.
	f, held, err = w.SelectAt(1000)
	if err != nil || held || f.Ref.Seq != 1 {
		t.Fatalf("newer frame select: %v held=%v f=%+v", err, held, f)
	}
}

func TestCanonicalParamsStable(t *testing.T) {
	ls := sampleLayers()
	p1 := CanonicalParams(640, 360, ls)
	p2 := CanonicalParams(640, 360, ls)
	if p1 != p2 || !strings.Contains(p1, "640x360|main;") {
		t.Fatalf("canonical params unstable or malformed: %q", p1)
	}
	// Shuffled Z order must canonicalize identically.
	shuffled := []LayerSpec{ls[1], ls[0]}
	if CanonicalParams(640, 360, shuffled) != p1 {
		t.Fatal("canonical params must be order-independent")
	}
}

func TestBuildPlanOverflow(t *testing.T) {
	b, _ := NewBuilder(640, 360, r25(), sampleLayers())
	_, err := b.BuildPlan(math.MaxInt64)
	if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindOverflow {
		t.Fatalf("want overflow, got %v", err)
	}
}
