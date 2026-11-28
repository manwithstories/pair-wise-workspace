package render

import (
	"image"
	"image/color"

	"github.com/disintegration/imaging"

	"relay/internal/clock"
	"relay/internal/timeline"
)

// Composer turns plans into PNG bytes. It owns the decoder so alternate
// implementations (e.g. cache-validated decoders) can be injected.
type Composer struct {
	decode Decoder
	bg     color.Color
}

// NewComposer builds a composer with the given PNG decoder and background.
func NewComposer(d Decoder, bg color.Color) *Composer {
	if d == nil {
		d = DefaultDecoder
	}
	if bg == nil {
		bg = color.NRGBA{R: 0, G: 0, B: 0, A: 255}
	}
	return &Composer{decode: d, bg: bg}
}

// Compose resolves every layer of plan against the raw frame lookup and
// returns the encoded output PNG. lookup maps each layer's frame digest to
// its validated PNG bytes.
func (c *Composer) Compose(plan *timeline.Plan, lookup map[string][]byte) ([]byte, error) {
	canvas := newCanvas(plan.CanvasW, plan.CanvasH, c.bg)
	prepared := make([]*PreparedLayer, 0, len(plan.Layers))
	for _, pl := range plan.Layers {
		raw, ok := lookup[pl.Digest]
		if !ok {
			return nil, clock.NewError(pl.Ref, clock.PhaseRender, -1, clock.KindMissing,
				"no raw frame registered for digest %s", pl.Digest)
		}
		src, err := c.decode(raw)
		if err != nil {
			return nil, clock.NewError(pl.Ref, clock.PhaseRender, -1, clock.KindCRC,
				"decode failed: %v", err)
		}
		layer, err := Prepare(pl, src, plan.CanvasW, plan.CanvasH)
		if err != nil {
			return nil, err
		}
		prepared = append(prepared, layer)
	}
	// Plan layers already arrive Z-sorted; enforce defensively anyway.
	for _, l := range prepared {
		compositeOver(canvas, l)
	}
	return Encode(canvas)
}

// compositeOver blends src over dst using standard source-over alpha
// compositing in non-premultiplied NRGBA space, with integer half-up
// rounding. Coordinates outside the canvas are clipped. Source layers are
// always *image.NRGBA (imaging produces NRGBA) so straight channels are
// read directly from Pix; At().RGBA() would pre-multiply them and double
// the alpha.
func compositeOver(dst *image.NRGBA, src *PreparedLayer) {
	nrgba, ok := src.Img.(*image.NRGBA)
	if !ok {
		// Defensive conversion for any non-NRGBA decoded source.
		nrgba = imaging.Clone(src.Img)
	}
	sb := nrgba.Bounds()
	db := dst.Bounds()
	for y := sb.Min.Y; y < sb.Max.Y; y++ {
		dy := src.Y + (y - sb.Min.Y)
		if dy < db.Min.Y || dy >= db.Max.Y {
			continue
		}
		for x := sb.Min.X; x < sb.Max.X; x++ {
			dx := src.X + (x - sb.Min.X)
			if dx < db.Min.X || dx >= db.Max.X {
				continue
			}
			si := nrgba.PixOffset(x, y)
			sR := int(nrgba.Pix[si])
			sG := int(nrgba.Pix[si+1])
			sB := int(nrgba.Pix[si+2])
			sA := int(nrgba.Pix[si+3])
			if sA == 0 {
				continue
			}
			di := dst.PixOffset(dx, dy)
			da := int(dst.Pix[di+3])
			if sA == 255 {
				dst.Pix[di] = uint8(sR)
				dst.Pix[di+1] = uint8(sG)
				dst.Pix[di+2] = uint8(sB)
				dst.Pix[di+3] = 255
				continue
			}
			// Premultiplied source-over in integer 0..255 space:
			//   outPremC = sC*sA/255 + dPremC*(255-sA)/255
			//   outA     = sA     + da*(255-sA)/255
			// then un-premultiply to store straight NRGBA.
			inv := 255 - sA
			outA := sA + halfUp(da*inv, 255)
			if outA > 255 {
				outA = 255
			}
			if outA == 0 {
				continue
			}
			dR := int(dst.Pix[di])
			dG := int(dst.Pix[di+1])
			dB := int(dst.Pix[di+2])
			premR := halfUp(sR*sA, 255) + halfUp(halfUp(dR*da, 255)*inv, 255)
			premG := halfUp(sG*sA, 255) + halfUp(halfUp(dG*da, 255)*inv, 255)
			premB := halfUp(sB*sA, 255) + halfUp(halfUp(dB*da, 255)*inv, 255)
			dst.Pix[di] = uint8(clamp255(halfUp(premR*255, outA)))
			dst.Pix[di+1] = uint8(clamp255(halfUp(premG*255, outA)))
			dst.Pix[di+2] = uint8(clamp255(halfUp(premB*255, outA)))
			dst.Pix[di+3] = uint8(outA)
		}
	}
}

func halfUp(a, b int) int {
	if b <= 0 {
		return 0
	}
	return (a + b/2) / b
}

func clamp255(v int) int {
	if v > 255 {
		return 255
	}
	if v < 0 {
		return 0
	}
	return v
}
