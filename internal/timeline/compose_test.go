package timeline

import (
	"image"
	"image/color"
	"testing"

	"archivecheck/internal/adapter"
	"archivecheck/internal/media"
)

func solidLoader(cols map[string]color.RGBA) FrameLoader {
	return func(fr media.FrameRef) (image.Image, error) {
		return Solid(fr.Width, fr.Height, cols[fr.Track]), nil
	}
}

func composePlan(t *testing.T, tracks []LayerSpec, frames int) Plan {
	t.Helper()
	ms := make([]adapter.Manifest, len(tracks))
	for i, s := range tracks {
		ms[i] = manifest(s.Name, frames, [2]int{8, 8})
	}
	p, err := Build(tracks, ms, 24)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestComposeLayerOrderOpacityAndGaps(t *testing.T) {
	tracks := []LayerSpec{
		{Name: "bg", Layer: 0, Opacity: 1},
		{Name: "mid", Layer: 1, Opacity: 0.5},
		{Name: "fg", Layer: 2, Opacity: 1},
	}
	ms := []adapter.Manifest{
		manifest("bg", 4, [2]int{8, 8}),
		manifest("mid", 4, [2]int{8, 8}),
		manifest("fg", 2, [2]int{8, 8}), // ends early => gap later
	}
	p, err := Build(tracks, ms, 24)
	if err != nil {
		t.Fatal(err)
	}
	cols := map[string]color.RGBA{
		"bg":  {R: 0, G: 0, B: 255, A: 255},
		"mid": {R: 255, G: 0, B: 0, A: 255},
		"fg":  {R: 0, G: 255, B: 0, A: 255},
	}
	f0, err := p.Compose(0, solidLoader(cols), ComposeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f0.Layers) != 3 || len(f0.GapTracks) != 0 {
		t.Fatalf("frame0 layers=%v gaps=%v", f0.Layers, f0.GapTracks)
	}
	// fg fully covers, so top pixel is green.
	if r, g, b, _ := f0.Image.At(3, 3).RGBA(); r != 0 || g != 0xffff || b != 0 {
		t.Fatalf("top pixel = %d,%d,%d", r>>8, g>>8, b>>8)
	}
	// At 2/24s + epsilon fg is gone: mid red at 50% over blue.
	tAfter := p.Tracks[2].Clips[0].OutNs + 1
	f2, err := p.Compose(tAfter, solidLoader(cols), ComposeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f2.GapTracks) != 1 || f2.GapTracks[0] != "fg" {
		t.Fatalf("gaps=%v", f2.GapTracks)
	}
	r, _, b, _ := f2.Image.At(0, 0).RGBA()
	if r < 0x7000 || b < 0x7000 {
		t.Fatalf("blend r=%x b=%x", r, b)
	}
	// Frame 3 exists on bg only; nothing copied from mid.
	f3, _ := p.Compose(ms[0].Frames[3].TimestampNs, solidLoader(cols), ComposeOptions{})
	if f3.Layers[0] != "bg" {
		t.Fatalf("layers=%v", f3.Layers)
	}
}

func TestComposeEmptyAndOversize(t *testing.T) {
	tracks := []LayerSpec{{Name: "a", Layer: 0, Opacity: 1}}
	p := composePlan(t, tracks, 2)
	p.Width, p.Height = 512, 512
	_, err := p.Compose(0, solidLoader(nil), ComposeOptions{MaxPixels: 1024})
	f, ok := media.AsFault(err)
	if !ok || f.Code != media.FaultFrameTooLarge {
		t.Fatalf("want frame_too_large got %v", err)
	}
	if _, err := p.Compose(0, nil, ComposeOptions{}); err == nil {
		t.Fatal("nil loader accepted")
	}
}

func TestComposePropagatesLoaderFault(t *testing.T) {
	tracks := []LayerSpec{{Name: "a", Layer: 0, Opacity: 1}, {Name: "b", Layer: 1, Opacity: 1}}
	p := composePlan(t, tracks, 2)
	bad := func(fr media.FrameRef) (image.Image, error) {
		if fr.Track == "b" {
			return nil, media.NewFault(media.FaultHashMismatch, media.StageTimeline, "boom").WithRecoverable(true)
		}
		return Solid(8, 8, color.RGBA{A: 255}), nil
	}
	_, err := p.Compose(0, bad, ComposeOptions{})
	f, ok := media.AsFault(err)
	if !ok || f.Code != media.FaultHashMismatch || !f.Recoverable {
		t.Fatalf("err=%v", err)
	}
	if f.Track != "b" || !f.HasFrame {
		t.Fatalf("fault lost frame context: %v", err)
	}
}
