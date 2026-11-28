package render

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"testing"

	"relay/internal/clock"
	"relay/internal/timeline"
)

func solidPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	out, err := Encode(img)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func planned(track string, z, x, y, w, h int, opacity uint8, digest string) timeline.PlannedLayer {
	return timeline.PlannedLayer{
		Spec: timeline.LayerSpec{
			Track: track, Z: z, X: x, Y: y, Width: w, Height: h, Opacity: opacity, HoldMS: 1000,
		},
		Ref:    clock.FrameRef{Node: "n", Track: track, Seq: 0},
		Digest: digest,
	}
}

func TestComposeDeterministic(t *testing.T) {
	raw := solidPNG(t, 8, 8, color.RGBA{R: 200, G: 10, B: 40, A: 255})
	dig := digestOf(raw)
	plan := &timeline.Plan{
		Index: 0, PTSMS: 0, CanvasW: 16, CanvasH: 16,
		Layers: []timeline.PlannedLayer{planned("main", 0, 0, 0, 16, 16, 255, dig)},
	}
	c := NewComposer(DefaultDecoder, color.NRGBA{A: 255})
	out1, err := c.Compose(plan, map[string][]byte{dig: raw})
	if err != nil {
		t.Fatal(err)
	}
	out2, err := c.Compose(plan, map[string][]byte{dig: raw})
	if err != nil {
		t.Fatal(err)
	}
	if digestOf(out1) != digestOf(out2) {
		t.Fatal("identical plans must encode to identical bytes")
	}
	img, err := png.Decode(bytes.NewReader(out1))
	if err != nil {
		t.Fatal(err)
	}
	if got := img.Bounds().Dx(); got != 16 || img.Bounds().Dy() != 16 {
		t.Fatalf("canvas size = %dx%d", img.Bounds().Dx(), img.Bounds().Dy())
	}
}

func TestComposeZOrderAndOpacity(t *testing.T) {
	bg := solidPNG(t, 4, 4, color.RGBA{R: 0, G: 0, B: 0, A: 255})
	top := solidPNG(t, 2, 2, color.RGBA{R: 255, G: 255, B: 255, A: 255})
	dBg, dTop := digestOf(bg), digestOf(top)
	plan := &timeline.Plan{
		Index: 1, CanvasW: 4, CanvasH: 4,
		Layers: []timeline.PlannedLayer{
			planned("base", 0, 0, 0, 4, 4, 255, dBg),
			planned("overlay", 1, 0, 0, 2, 2, 128, dTop),
		},
	}
	c := NewComposer(DefaultDecoder, color.NRGBA{A: 255})
	out, err := c.Compose(plan, map[string][]byte{dBg: bg, dTop: top})
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(out))
	// Blended pixel: white at alpha 128 over black. R should be ~half.
	r, _, _, _ := img.At(0, 0).RGBA()
	v := int(r >> 8)
	if v < 110 || v > 146 {
		t.Fatalf("blended R=%d outside expected half-white range", v)
	}
	// Untouched region stays black.
	if r2, _, _, _ := img.At(3, 3).RGBA(); r2 != 0 {
		t.Fatalf("background pixel altered: R=%d", r2>>8)
	}
}

func TestPrepareCropOverflow(t *testing.T) {
	raw := solidPNG(t, 4, 4, color.RGBA{A: 255})
	img, _ := DefaultDecoder(raw)
	pl := planned("main", 0, 0, 0, 4, 4, 255, "x")
	pl.Spec.Crop = timeline.Rect{X0: 0, Y0: 0, X1: 99, Y1: 99}
	if _, err := Prepare(pl, img, 4, 4); err == nil {
		t.Fatal("crop outside source must fail")
	}
}

func TestPrepareAnchorOverflow(t *testing.T) {
	raw := solidPNG(t, 4, 4, color.RGBA{A: 255})
	img, _ := DefaultDecoder(raw)
	pl := planned("main", 0, 5, 5, 4, 4, 255, "x")
	if _, err := Prepare(pl, img, 8, 8); err == nil {
		t.Fatal("anchor outside canvas must fail")
	}
}

func TestComposeMissingDigest(t *testing.T) {
	plan := &timeline.Plan{CanvasW: 4, CanvasH: 4,
		Layers: []timeline.PlannedLayer{planned("main", 0, 0, 0, 4, 4, 255, "nope")}}
	c := NewComposer(DefaultDecoder, color.NRGBA{A: 255})
	if _, err := c.Compose(plan, map[string][]byte{}); err == nil {
		t.Fatal("missing digest lookup must fail")
	}
}
