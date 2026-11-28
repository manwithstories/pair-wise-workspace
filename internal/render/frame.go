// Package render composites off-screen review frames with imaging and
// computes deterministic pixel statistics.
package render

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"

	"github.com/disintegration/imaging"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/subtitle"
	"pairflow/internal/timeline"
)

// Frame is one composited review image plus its delivery identity.
type Frame struct {
	Index int
	// PTS is the frame's presentation tick on the shared timeline.
	PTS int64
	// FrameNumber is the PTS divided by the rate's frame duration.
	FrameNumber int64
	Image       *image.NRGBA
	SHA256      string
	Bytes       int
	// ActiveCues is the number of composed cues overlapping the frame.
	ActiveCues int
	// ClipPixels is the number of screen pixels cut by overflow layout.
	ClipPixels int
	// Empty reports that no cue overlapped the frame.
	Empty bool
	// ChangedPixels counts pixels differing from the previous empty
	// baseline, one of the delivery statistics.
	ChangedPixels int
}

// Canvas draws the neutral 2:1 grey base plate plus a sparse deterministic
// grid so pixel diffs are meaningful without any external assets.
func Canvas(spec timeline.FrameSpec) *image.NRGBA {
	img := imaging.New(spec.Width, spec.Height, color.NRGBA{R: 32, G: 32, B: 32, A: 255})
	grid := color.NRGBA{R: 72, G: 72, B: 72, A: 255}
	for x := 0; x < spec.Width; x += 64 {
		for y := 0; y < spec.Height; y++ {
			setPix(img, x, y, grid)
		}
	}
	for y := 0; y < spec.Height; y += 64 {
		for x := 0; x < spec.Width; x++ {
			setPix(img, x, y, grid)
		}
	}
	return img
}

// Compose paints the active subtitle bands onto a fresh canvas. Each box
// gets a priority-tinted fill and one solid glyph bar per text line, so
// frames are visually checkable and byte-stable across runs.
func Compose(tl *timeline.Timeline, t int64, spec timeline.FrameSpec) (*image.NRGBA, int) {
	img := Canvas(spec)
	boxes := tl.Layout(t, spec)
	clipPixels := 0
	for _, b := range boxes {
		clipPixels += b.ClipPixels
		drawBox(img, b, spec)
	}
	return img, clipPixels
}

func drawBox(img *image.NRGBA, b timeline.Box, spec timeline.FrameSpec) {
	fill := priorityFill(b.Priority)
	// Clamp the visible rectangle for drawing; clipping stats were already
	// counted against the unclamped box.
	x0, y0, x1, y1 := b.X, b.Y, b.X+b.W, b.Y+b.H
	if y0 < 0 {
		y0 = 0
	}
	if y1 > spec.Height {
		y1 = spec.Height
	}
	if x0 < 0 {
		x0 = 0
	}
	if x1 > spec.Width {
		x1 = spec.Width
	}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			setPix(img, x, y, fill)
		}
	}
	glyph := color.NRGBA{R: 240, G: 240, B: 240, A: 255}
	for line := 0; line < b.Lines; line++ {
		ly := b.Y + line*spec.LineHeight + spec.LineHeight/3
		if ly < 0 || ly >= spec.Height {
			continue
		}
		for dy := 0; dy < spec.LineHeight/3 && ly+dy < spec.Height; dy++ {
			for x := b.X + 2; x < b.X+b.W-2 && x < spec.Width; x++ {
				if x < 0 {
					continue
				}
				setPix(img, x, ly+dy, glyph)
			}
		}
	}
}

func priorityFill(priority int) color.NRGBA {
	switch priority % 5 {
	case 0:
		return color.NRGBA{R: 22, G: 54, B: 110, A: 255}
	case 1:
		return color.NRGBA{R: 84, G: 24, B: 70, A: 255}
	case 2:
		return color.NRGBA{R: 20, G: 78, B: 44, A: 255}
	case 3:
		return color.NRGBA{R: 96, G: 64, B: 12, A: 255}
	default:
		return color.NRGBA{R: 40, G: 40, B: 40, A: 255}
	}
}

// EncodePNG writes a deterministic PNG: compression is fixed and no
// metadata bytes vary between runs, so the SHA-256 is reproducible.
func EncodePNG(img *image.NRGBA) ([]byte, error) {
	var buf bytesBuffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("render: png encode: %w", err)
	}
	return buf.Bytes(), nil
}

// WritePNG writes the encoded bytes to path atomically via a temp file.
func WritePNG(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("render: write %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("render: rename %s: %w", path, err)
	}
	return nil
}

// RenderFrame composites and hashes one frame at t.
func RenderFrame(tl *timeline.Timeline, t int64, opts Options) (Frame, error) {
	img, clip := Compose(tl, t, opts.Spec)
	data, err := EncodePNG(img)
	if err != nil {
		return Frame{}, err
	}
	fn, err := clock.TicksToFrames(t, opts.Rate)
	if err != nil {
		return Frame{}, fault.New(fault.StageRender, "E_FRAME_ALIGN", opts.Source, t, "",
			"frame boundary is not aligned: %v", err)
	}
	active := tl.ActiveAt(t)
	return Frame{
		Index:       opts.Index,
		PTS:         t,
		FrameNumber: fn,
		Image:       img,
		SHA256:      Sum(data),
		Bytes:       len(data),
		ActiveCues:  len(active),
		ClipPixels:  clip,
		Empty:       len(active) == 0,
	}, nil
}

// Options configures frame generation.
type Options struct {
	Rate   clock.FrameRate
	Spec   timeline.FrameSpec
	Source string
	Index  int
}

// CueTextAt is a presentation helper for the terminal demo.
func CueTextAt(cues []subtitle.Cue, t int64) string {
	hit := subtitle.CueAt(cues, t)
	if len(hit) == 0 {
		return ""
	}
	return hit[0].Text
}

// setPix writes one NRGBA pixel without an alpha premultiply, so encoded
// bytes stay identical on every platform.
func setPix(img *image.NRGBA, x, y int, c color.NRGBA) {
	if x < 0 || y < 0 || x >= img.Bounds().Dx() || y >= img.Bounds().Dy() {
		return
	}
	i := img.PixOffset(x, y)
	img.Pix[i+0] = c.R
	img.Pix[i+1] = c.G
	img.Pix[i+2] = c.B
	img.Pix[i+3] = c.A
}
