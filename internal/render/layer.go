// Package render composites validated source frames into off-screen
// output PNGs following a timeline.Plan. All pixel operations go through
// the disintegration/imaging library; opacity blending is implemented on
// top with integer math and one fixed rounding rule, so identical plans
// and inputs always yield byte-identical PNG bytes.
package render

import (
	"bytes"
	"image"
	"image/color"
	"image/png"

	"github.com/disintegration/imaging"

	"relay/internal/clock"
	"relay/internal/timeline"
)

// Decoder turns raw PNG bytes into an in-memory image. It is a function
// field so tests and the cache subsystem can share one implementation.
type Decoder func(raw []byte) (image.Image, error)

// DefaultDecoder decodes PNG payloads via the standard library.
func DefaultDecoder(raw []byte) (image.Image, error) {
	return png.Decode(bytes.NewReader(raw))
}

// PreparedLayer is a cropped, scaled and opacity-adjusted layer pinned to
// its output anchor, ready for alpha compositing.
type PreparedLayer struct {
	Img image.Image
	X   int
	Y   int
	Z   int
}

// Prepare applies one planned layer's geometric pipeline:
//
//	crop (source space) -> scale (imaging.Lanczos) -> opacity -> anchor
//
// A zero crop rect means "use the whole frame". The source frame must
// actually cover the declared crop; out-of-range crops are size faults.
func Prepare(pl timeline.PlannedLayer, src image.Image, canvasW, canvasH int) (*PreparedLayer, error) {
	spec := pl.Spec
	ref := pl.Ref
	bounds := src.Bounds()
	full := image.Rect(0, 0, bounds.Dx(), bounds.Dy())
	crop := full
	if !spec.Crop.Empty() {
		crop = image.Rect(spec.Crop.X0, spec.Crop.Y0, spec.Crop.X1, spec.Crop.Y1)
		if !crop.In(full) {
			return nil, clock.NewError(ref, clock.PhaseRender, -1, clock.KindSize,
				"crop %v outside source %v", crop, full)
		}
	}
	cropped := imaging.Crop(src, crop)
	w, h := timeline.ScaleSize(crop.Dx(), crop.Dy(), spec.Width, spec.Height)
	if w <= 0 || h <= 0 {
		return nil, clock.NewError(ref, clock.PhaseRender, -1, clock.KindSize,
			"non-positive scaled size %dx%d", w, h)
	}
	scaled := imaging.Resize(cropped, w, h, imaging.Lanczos)
	if spec.Opacity != 255 {
		scaled = applyOpacity(scaled, spec.Opacity)
	}
	if spec.X+w > canvasW || spec.Y+h > canvasH || spec.X < 0 || spec.Y < 0 {
		return nil, clock.NewError(ref, clock.PhaseRender, -1, clock.KindSize,
			"layer anchor (%d,%d)+%dx%d overflows canvas %dx%d",
			spec.X, spec.Y, w, h, canvasW, canvasH)
	}
	return &PreparedLayer{Img: scaled, X: spec.X, Y: spec.Y, Z: spec.Z}, nil
}

// applyOpacity multiplies every pixel's alpha channel by opacity/255 using
// half-up rounding. RGB channels are untouched; PNG output remains RGBA.
func applyOpacity(src image.Image, opacity uint8) *image.NRGBA {
	dst := imaging.Clone(src)
	b := dst.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			i := dst.PixOffset(x, y)
			a := int(dst.Pix[i+3])
			av, _ := clock.HalfUp(int64(a)*int64(opacity), 255)
			a = int(av)
			if a > 255 {
				a = 255
			}
			dst.Pix[i+3] = uint8(a)
		}
	}
	return dst
}

// Encode renders an image to deterministic PNG bytes. The standard
// encoder is used with default compression; no timestamps are embedded,
// so equal pixels always encode to equal bytes.
func Encode(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.DefaultCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// opaque fills a fresh canvas with one solid color (the output template
// background). Kept tiny to avoid an imaging dependency on fills.
func newCanvas(w, h int, bg color.Color) *image.NRGBA {
	c := image.NewNRGBA(image.Rect(0, 0, w, h))
	fill := color.NRGBAModel.Convert(bg).(color.NRGBA)
	for i := 0; i < len(c.Pix); i += 4 {
		c.Pix[i] = fill.R
		c.Pix[i+1] = fill.G
		c.Pix[i+2] = fill.B
		c.Pix[i+3] = fill.A
	}
	return c
}
