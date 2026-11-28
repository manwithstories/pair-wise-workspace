package render_test

import (
	"image"
	"image/color"
	"testing"

	"pairflow/internal/clock"
	"pairflow/internal/render"
	"pairflow/internal/subtitle"
	"pairflow/internal/timeline"
)

func buildTimeline(t *testing.T) *timeline.Timeline {
	t.Helper()
	tracks := []timeline.Track{
		{Name: "eng", Priority: 0, Cues: []subtitle.Cue{
			{Track: "eng", Index: 0, Start: 0, End: 90000, Text: "hello"},
		}},
		{Name: "chi", Priority: 1, Cues: []subtitle.Cue{
			{Track: "chi", Index: 0, Start: 45000, End: 135000, Text: "ni hao\nfriend"},
		}},
	}
	tl, errs := timeline.Compose(tracks, 180000, clock.Rate25)
	if len(errs) != 0 {
		t.Fatalf("compose: %v", errs)
	}
	return tl
}

func TestCanvasIsDeterministicAndNeutral(t *testing.T) {
	spec := timeline.DefaultFrameSpec()
	a := render.Canvas(spec)
	b := render.Canvas(spec)
	same := true
	for i := range a.Pix {
		if a.Pix[i] != b.Pix[i] {
			same = false
			break
		}
	}
	if !same {
		t.Fatal("canvas is not byte-stable")
	}
	if a.Bounds().Dx() != spec.Width || a.Bounds().Dy() != spec.Height {
		t.Errorf("size = %v", a.Bounds())
	}
}

func TestEncodePNGIsReproducible(t *testing.T) {
	img := render.Canvas(timeline.DefaultFrameSpec())
	d1, err := render.EncodePNG(img)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := render.EncodePNG(img)
	if err != nil {
		t.Fatal(err)
	}
	if render.Sum(d1) != render.Sum(d2) {
		t.Error("identical images produced different hashes")
	}
	if _, err := render.DecodePNG(d1); err != nil {
		t.Errorf("decode: %v", err)
	}
}

func TestRenderFrameCountsCuesAndHashes(t *testing.T) {
	tl := buildTimeline(t)
	opts := render.Options{Rate: clock.Rate25, Spec: timeline.DefaultFrameSpec()}
	f0, err := render.RenderFrame(tl, 0, opts)
	if err != nil {
		t.Fatal(err)
	}
	if f0.ActiveCues != 1 || f0.Empty {
		t.Errorf("frame 0 = %+v", f0)
	}
	if f0.FrameNumber != 0 {
		t.Errorf("frame number = %d", f0.FrameNumber)
	}
	f2, err := render.RenderFrame(tl, 57600, opts)
	if err != nil {
		t.Fatal(err)
	}
	if f2.ActiveCues != 2 || f2.ClipPixels != 0 {
		t.Errorf("overlap frame = %+v", f2)
	}
	f5, err := render.RenderFrame(tl, 133200, opts)
	if err != nil {
		t.Fatal(err)
	}
	if f5.ActiveCues != 1 {
		t.Errorf("tail frame before end should have 1 cue: %+v", f5)
	}
}

func TestRenderFrameRejectsOffGrid(t *testing.T) {
	tl := buildTimeline(t)
	_, err := render.RenderFrame(tl, 1234, render.Options{Rate: clock.Rate25, Spec: timeline.DefaultFrameSpec()})
	if err == nil {
		t.Fatal("off-grid frame boundary must be rejected")
	}
}

func TestChangedPixels(t *testing.T) {
	a := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	b := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	if n := render.ChangedPixels(a, b); n != 0 {
		t.Errorf("identical = %d", n)
	}
	b.SetNRGBA(3, 4, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	b.Pix[b.PixOffset(3, 4)] = 200
	// Alpha-only change must not count.
	if n := render.ChangedPixels(a, b); n != 1 {
		t.Errorf("rgb change = %d, want 1", n)
	}
	b.SetNRGBA(3, 4, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	if n := render.ChangedPixels(a, b); n != 0 {
		t.Errorf("restored = %d", n)
	}
}

func TestAccumulatorTotals(t *testing.T) {
	tl := buildTimeline(t)
	spec := timeline.DefaultFrameSpec()
	acc := render.NewAccumulator(tl.Duration, spec)
	rate := clock.Rate25
	for ts := int64(0); ts < 180000; ts += rate.TicksPerFrame {
		f, err := render.RenderFrame(tl, ts, render.Options{Rate: rate, Spec: spec, Index: int(ts / rate.TicksPerFrame)})
		if err != nil {
			t.Fatal(err)
		}
		acc.Add(f)
	}
	s := acc.Stats()
	if s.Frames != 50 {
		t.Fatalf("frames = %d, want 50", s.Frames)
	}
	if s.EmptyFrames == 0 || s.FramesWithCues == 0 {
		t.Errorf("empty=%d withcues=%d", s.EmptyFrames, s.FramesWithCues)
	}
	if s.ChangedPixels == 0 {
		t.Error("changed pixels must be non-zero across a cue boundary")
	}
	tryAgain := render.NewAccumulator(tl.Duration, spec)
	for ts := int64(0); ts < 180000; ts += rate.TicksPerFrame {
		f, _ := render.RenderFrame(tl, ts, render.Options{Rate: rate, Spec: spec})
		tryAgain.Add(f)
	}
	if tryAgain.Stats().ChangedPixels != s.ChangedPixels {
		t.Error("changed pixel total is not reproducible")
	}
	if tryAgain.Stats().TotalBytes != s.TotalBytes {
		t.Error("byte total is not reproducible")
	}
}

func TestClipPixelsReachStats(t *testing.T) {
	spec := timeline.FrameSpec{Width: 320, Height: 120, LineHeight: 18, GlyphWidth: 8, Margin: 10}
	tracks := []timeline.Track{{Name: "t"}}
	for i := 0; i < 20; i++ {
		tracks[0].Cues = append(tracks[0].Cues, subtitle.Cue{
			Track: "t", Index: i, Start: 0, End: 100000, Text: "overflow",
		})
	}
	tl, errs := timeline.Compose(tracks, 200000, clock.Rate25)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	f, err := render.RenderFrame(tl, 0, render.Options{Rate: clock.Rate25, Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	if f.ClipPixels == 0 {
		t.Error("overflow layout must report clip pixels")
	}
	acc := render.NewAccumulator(tl.Duration, spec)
	acc.Add(f)
	if s := acc.Stats(); s.Clipped == 0 || s.ClippedFrames != 1 {
		t.Errorf("stats = %+v", s)
	}
}

func TestBitrateAndDelta(t *testing.T) {
	bps, err := render.Bitrate(90000, 90000)
	if err != nil {
		t.Fatal(err)
	}
	if bps != 720000 {
		t.Errorf("bitrate = %v", bps)
	}
	if _, err := render.Bitrate(1, 0); err == nil {
		t.Error("zero duration must fail")
	}
	// 10% under target.
	if d := render.DeltaPct(720000, 800000); d != -10 {
		t.Errorf("delta = %v, want -10", d)
	}
}
