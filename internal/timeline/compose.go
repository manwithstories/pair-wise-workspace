package timeline

import (
	"image"
	"image/color"
	"image/draw"

	"github.com/disintegration/imaging"

	"archivecheck/internal/media"
	"archivecheck/internal/timeline/loader"
)

// ComposeOptions controls off-screen compositing.
type ComposeOptions struct {
	// MaxPixels bounds width*height for a composed image.
	MaxPixels int
}

func (o ComposeOptions) maxPixels() int {
	if o.MaxPixels <= 0 {
		return 2048 * 2048
	}
	return o.MaxPixels
}

// Frame is one composited output sample.
type Frame struct {
	Index     int         `json:"index"`
	TimeNs    int64       `json:"time_ns"`
	Width     int         `json:"width"`
	Height    int         `json:"height"`
	Image     image.Image `json:"-"`
	Layers    []string    `json:"layers"`
	GapTracks []string    `json:"gap_tracks"`
	SHA256    string      `json:"sha256"`
}

// FrameLoader resolves the pixels for one source frame. It is a seam so the
// composer can be tested without files on disk.
type FrameLoader func(fr media.FrameRef) (image.Image, error)

// Compose renders the frame scheduled at t. Tracks below have lower layer
// numbers. Missing tracks stay as transparent gaps; no neighbour is reused.
// Overlap is resolved by layer order and per-clip opacity, and imaging.Resize
// handles clips whose dimensions differ from the composition (none should,
// because Build enforces equality, but the resize keeps this defensive).
func (p Plan) Compose(t int64, load FrameLoader, opts ComposeOptions) (Frame, error) {
	if p.Width*p.Height > opts.maxPixels() {
		return Frame{}, media.NewFault(media.FaultFrameTooLarge, media.StageTimeline,
			"composition %dx%d exceeds %d pixels", p.Width, p.Height, opts.maxPixels())
	}
	if load == nil {
		return Frame{}, media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
			"compose requires a frame loader")
	}
	out := image.NewRGBA(image.Rect(0, 0, p.Width, p.Height))
	frame := Frame{TimeNs: t, Width: p.Width, Height: p.Height}
	for _, tr := range p.Tracks {
		clip := p.ClipAt(tr, t)
		if clip == nil {
			frame.GapTracks = append(frame.GapTracks, tr.Name)
			continue
		}
		ref, err := FrameAt(*clip, p.Timebase, t)
		if err != nil {
			return Frame{}, err
		}
		src, err := load(ref)
		if err != nil {
			if f, ok := media.AsFault(err); ok {
				f.Track, f.Frame, f.HasFrame = tr.Name, ref.Sequence, true
				if !f.Span.Set {
					f.Span = media.TimeSpan{StartNs: clip.InNs, EndNs: clip.OutNs, Set: true}
				}
			}
			return Frame{}, err
		}
		layer := src
		if b := src.Bounds(); b.Dx() != p.Width || b.Dy() != p.Height {
			layer = imaging.Resize(src, p.Width, p.Height, imaging.Lanczos)
		}
		drawLayer(out, layer, clip.Opacity)
		frame.Layers = append(frame.Layers, tr.Name)
	}
	if len(frame.Layers) == 0 {
		return Frame{}, media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
			"sample %dns has no active track", t).WithSpan(t, t)
	}
	frame.Image = out
	return frame, nil
}

// drawLayer blends src over dst at the given opacity, replacing transparent
// destination pixels exactly so an empty gap remains empty, not black.
func drawLayer(dst *image.RGBA, src image.Image, opacity float64) {
	if opacity >= 1 {
		draw.Draw(dst, dst.Bounds(), src, src.Bounds().Min, draw.Over)
		return
	}
	if opacity <= 0 {
		return
	}
	b := dst.Bounds()
	sb := src.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			sr, sg, sb2, sa := src.At(sb.Min.X+x, sb.Min.Y+y).RGBA()
			if sa == 0 {
				continue
			}
			alpha := float64(sa) / 65535 * opacity
			dr := uint32(dst.Pix[dst.PixOffset(x, y)+0])
			dg := uint32(dst.Pix[dst.PixOffset(x, y)+1])
			db := uint32(dst.Pix[dst.PixOffset(x, y)+2])
			da := uint32(dst.Pix[dst.PixOffset(x, y)+3])
			r := uint8((float64(sr>>8)*alpha + float64(dr)*(1-alpha)*(float64(da)/255)))
			g := uint8((float64(sg>>8)*alpha + float64(dg)*(1-alpha)*(float64(da)/255)))
			bl := uint8((float64(sb2>>8)*alpha + float64(db)*(1-alpha)*(float64(da)/255)))
			a := uint8(alpha*255 + float64(da)*(1-alpha))
			i := dst.PixOffset(x, y)
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = r, g, bl, a
		}
	}
}

// Solid is a deterministic test/seed pattern generator.
func Solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: c}, image.Point{}, draw.Src)
	return img
}

var _ = loader.MaxEncodedBytes
