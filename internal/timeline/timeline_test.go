package timeline_test

import (
	"testing"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/subtitle"
	"pairflow/internal/timeline"
)

func cue(track string, start, end int64, text string, line int) subtitle.Cue {
	return subtitle.Cue{Track: track, Start: start, End: end, Text: text, Source: track + ".srt", SourceLine: line}
}

func TestComposeOrdersByStartThenPriorityThenName(t *testing.T) {
	tracks := []timeline.Track{
		{Name: "b", Priority: 1, Cues: []subtitle.Cue{
			cue("b", 90000, 180000, "b1", 1),
			cue("b", 180000, 270000, "b2", 3),
		}},
		{Name: "a", Priority: 0, Cues: []subtitle.Cue{
			cue("a", 90000, 180000, "a1", 1),
			cue("a", 270000, 360000, "a2", 5),
		}},
	}
	tl, errs := timeline.Compose(tracks, 1000000, clock.Rate25)
	if len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
	want := []string{"a1", "b1", "b2", "a2"}
	for i, w := range want {
		if tl.Ticks[i].Text != w {
			t.Errorf("tick %d = %q, want %q", i, tl.Ticks[i].Text, w)
		}
	}
	if tl.Duration != 360000 {
		t.Errorf("duration = %d", tl.Duration)
	}
}

func TestComposeIsIndependentOfTrackSliceOrder(t *testing.T) {
	mk := func(order int) *timeline.Timeline {
		a := timeline.Track{Name: "a", Priority: 2, Cues: []subtitle.Cue{cue("a", 90000, 180000, "x", 1)}}
		b := timeline.Track{Name: "b", Priority: 1, Cues: []subtitle.Cue{cue("b", 90000, 180000, "y", 1)}}
		c := timeline.Track{Name: "c", Priority: 1, Cues: []subtitle.Cue{cue("c", 180000, 270000, "z", 1)}}
		tracks := []timeline.Track{a, b, c}
		if order == 1 {
			tracks = []timeline.Track{c, b, a}
		}
		tl, errs := timeline.Compose(tracks, 1000000, clock.Rate25)
		if len(errs) != 0 {
			t.Fatalf("errors: %v", errs)
		}
		return tl
	}
	x, y := mk(0), mk(1)
	if len(x.Ticks) != len(y.Ticks) {
		t.Fatal("different tick counts")
	}
	for i := range x.Ticks {
		if x.Ticks[i].TrackName != y.Ticks[i].TrackName || x.Ticks[i].Text != y.Ticks[i].Text {
			t.Errorf("tick %d differs: %+v vs %+v", i, x.Ticks[i], y.Ticks[i])
		}
	}
}

func TestComposeRejectsBadCues(t *testing.T) {
	cases := []struct {
		name string
		cue  subtitle.Cue
		code string
	}{
		{"negative", cue("a", -5, 100, "x", 4), "E_CUE_NEGATIVE"},
		{"zero-duration", cue("a", 100, 100, "x", 4), "E_CUE_DURATION"},
		{"reversed", cue("a", 200, 100, "x", 4), "E_CUE_DURATION"},
		{"beyond", cue("a", 1000000, 2000000, "x", 4), "E_CUE_BEYOND_LIMIT"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, errs := timeline.Compose(
				[]timeline.Track{{Name: "a", Cues: []subtitle.Cue{c.cue}}},
				1000000, clock.Rate25)
			if len(errs) != 1 {
				t.Fatalf("want 1 error, got %v", errs)
			}
			fe, ok := fault.As(errs[0])
			if !ok || fe.Code != c.code {
				t.Errorf("code = %v, want %s", errs[0], c.code)
			}
			if fe.Offset != 4 {
				t.Errorf("offset = %d, want source line 4", fe.Offset)
			}
			if fe.Stage != fault.StageCompose {
				t.Errorf("stage = %s", fe.Stage)
			}
		})
	}
}

func TestComposeCollectsAllErrorsAndRefusesCommit(t *testing.T) {
	tracks := []timeline.Track{
		{Name: "a", Cues: []subtitle.Cue{
			cue("a", 200, 100, "bad", 2),
			cue("a", 1000000, 2000000, "late", 4),
		}},
		{Name: "b", Cues: []subtitle.Cue{cue("b", -1, 5, "neg", 1)}},
	}
	tl, errs := timeline.Compose(tracks, 1000000, clock.Rate25)
	if tl != nil {
		t.Fatal("timeline must be nil on errored compose")
	}
	if len(errs) != 3 {
		t.Fatalf("want 3 errors, got %d", len(errs))
	}
	off, stage, ok := fault.FirstOffset(errs)
	if !ok || stage != fault.StageCompose {
		t.Errorf("first offset = %d %s %v", off, stage, ok)
	}
	if off != 1 {
		t.Errorf("earliest source line = %d, want 1", off)
	}
}

func TestActiveAtBoundaries(t *testing.T) {
	tracks := []timeline.Track{{Name: "a", Cues: []subtitle.Cue{
		cue("a", 90000, 180000, "first", 1),
		cue("a", 180000, 270000, "second", 3),
		cue("a", 350000, 400000, "third", 5),
	}}}
	tl, _ := timeline.Compose(tracks, 500000, clock.Rate25)
	if got := tl.ActiveAt(90000); len(got) != 1 || got[0].Text != "first" {
		t.Errorf("at start = %+v", got)
	}
	if got := tl.ActiveAt(179999); len(got) != 1 || got[0].Text != "first" {
		t.Errorf("just before end = %+v", got)
	}
	if got := tl.ActiveAt(180000); len(got) != 1 || got[0].Text != "second" {
		t.Errorf("at adjacent start = %+v", got)
	}
	if got := tl.ActiveAt(300000); len(got) != 0 {
		t.Errorf("in gap = %+v", got)
	}
}

func TestOverlapLayoutIsDeterministicAndBottomAnchored(t *testing.T) {
	spec := timeline.DefaultFrameSpec()
	tracks := []timeline.Track{
		{Name: "hi", Priority: 0, Cues: []subtitle.Cue{cue("hi", 0, 90000, "top", 1)}},
		{Name: "lo", Priority: 5, Cues: []subtitle.Cue{cue("lo", 0, 90000, "bottom", 1)}},
	}
	tl, _ := timeline.Compose(tracks, 200000, clock.Rate25)
	boxes := tl.Layout(45000, spec)
	if len(boxes) != 2 {
		t.Fatalf("boxes = %d", len(boxes))
	}
	// Priority 0 renders nearest the bottom.
	if boxes[0].Track != "hi" || boxes[1].Track != "lo" {
		t.Errorf("layout order = %+v", boxes)
	}
	if boxes[0].Y <= boxes[1].Y {
		t.Errorf("higher priority should sit lower: %+v", boxes)
	}
	for _, b := range boxes {
		if b.Clipped {
			t.Errorf("in-frame boxes must not clip: %+v", b)
		}
	}
	again := tl.Layout(45000, spec)
	if again[0].X != boxes[0].X || again[0].Y != boxes[0].Y {
		t.Error("layout is not deterministic")
	}
}

func TestLayoutCountsOverflowAsClipPixels(t *testing.T) {
	spec := timeline.DefaultFrameSpec()
	// Twelve one-line cues overflow the vertical safe area.
	tracks := []timeline.Track{{Name: "many"}}
	for i := 0; i < 24; i++ {
		tracks[0].Cues = append(tracks[0].Cues, cue("many", 0, 90000, "line", i+1))
	}
	tl, errs := timeline.Compose(tracks, 200000, clock.Rate25)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	boxCount, pixels := tl.ClipStats(0, spec)
	if boxCount == 0 || pixels == 0 {
		t.Fatalf("expected out-of-frame clipping: boxes=%d pixels=%d", boxCount, pixels)
	}
	for _, b := range tl.Layout(0, spec) {
		if !b.Clipped {
			continue
		}
		visibleTop := b.Y
		if visibleTop < 0 {
			visibleTop = 0
		}
		visibleBottom := b.Y + b.H
		if visibleBottom > spec.Height {
			visibleBottom = spec.Height
		}
		visible := visibleBottom - visibleTop
		if visible < 0 {
			visible = 0
		}
		if want := (b.H - visible) * b.W; b.ClipPixels != want {
			t.Errorf("clip pixels = %d, want %d for box %+v", b.ClipPixels, want, b)
		}
	}
}

func TestTrackSetPriorityOrder(t *testing.T) {
	tracks := []timeline.Track{
		{Name: "z", Priority: 3, Cues: []subtitle.Cue{cue("z", 0, 10, "x", 1)}},
		{Name: "a", Priority: 1, Cues: []subtitle.Cue{cue("a", 10, 20, "y", 2)}},
		{Name: "m", Priority: 1, Cues: []subtitle.Cue{cue("m", 20, 30, "w", 3)}},
	}
	tl, _ := timeline.Compose(tracks, 200000, clock.Rate25)
	got := tl.TrackSet()
	if len(got) != 3 || got[0] != "a" || got[1] != "m" || got[2] != "z" {
		t.Errorf("track set = %v", got)
	}
}
