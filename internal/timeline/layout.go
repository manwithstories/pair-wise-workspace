package timeline

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// FrameSpec is the geometry of the review canvas.
type FrameSpec struct {
	Width, Height int
	LineHeight    int
	GlyphWidth    int
	Margin        int
}

// DefaultFrameSpec is the 640x360 review canvas used by the demo.
func DefaultFrameSpec() FrameSpec {
	return FrameSpec{Width: 640, Height: 360, LineHeight: 18, GlyphWidth: 8, Margin: 24}
}

// Box is one laid-out subtitle band in pixel space.
type Box struct {
	Track    string
	Priority int
	Seq      int
	Lines    int
	X, Y     int
	W, H     int
	// Clipped reports that part of the box lies outside the frame.
	Clipped bool
	// ClipPixels is the exact number of screen pixels cut away.
	ClipPixels int
}

// Layout stacks the active cues bottom-up: the lowest priority number sits
// nearest the bottom safe area, later cues stack above it. Cues push past
// the top safe area stay anchored where they would be and are marked
// clipped with their exact cut pixel count, so the delivery stats never
// hide out-of-frame text. The result depends only on the timeline and the
// frame spec, never on map iteration or floating point.
func (tl *Timeline) Layout(t int64, spec FrameSpec) []Box {
	active := tl.ActiveAt(t)
	boxes := make([]Box, 0, len(active))
	baseline := spec.Height - spec.Margin
	maxWidth := spec.Width - 2*spec.Margin
	for _, tk := range active {
		lines := strings.Count(tk.Text, "\n") + 1
		w := longestLineWidth(tk.Text, spec.GlyphWidth)
		if w > maxWidth {
			w = maxWidth
		}
		if w < spec.GlyphWidth {
			w = spec.GlyphWidth
		}
		h := lines * spec.LineHeight
		box := Box{
			Track: tk.TrackName, Priority: tk.Priority, Seq: tk.Seq,
			Lines: lines, X: spec.Margin, Y: baseline - h, W: w, H: h,
		}
		boxes = append(boxes, box)
		baseline -= h + spec.LineHeight/2
	}
	// Clip accounting in frame coordinates.
	for i := range boxes {
		b := &boxes[i]
		clippedTop := 0
		if b.Y < 0 {
			clippedTop = -b.Y
		}
		clippedBottom := 0
		if bottom := b.Y + b.H; bottom > spec.Height {
			clippedBottom = bottom - spec.Height
		}
		if clippedTop > 0 || clippedBottom > 0 {
			b.Clipped = true
			cut := minInt(clippedTop, b.H) + minInt(clippedBottom, b.H)
			b.ClipPixels = cut * b.W
		}
	}
	return boxes
}

// ClipStats sums layout clipping across all layers at tick t.
func (tl *Timeline) ClipStats(t int64, spec FrameSpec) (boxes int, pixels int) {
	for _, b := range tl.Layout(t, spec) {
		if b.Clipped {
			boxes++
			pixels += b.ClipPixels
		}
	}
	return boxes, pixels
}

func longestLineWidth(text string, glyph int) int {
	w := 0
	for _, line := range strings.Split(text, "\n") {
		n := utf8.RuneCountInString(line)
		if n > w {
			w = n
		}
	}
	return w * glyph
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// SortedTrackNames is a convenience for manifest track ordering.
func SortedTrackNames(tracks []Track) []string {
	out := make([]string, 0, len(tracks))
	for _, t := range tracks {
		out = append(out, t.Name)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if tracks[i].Priority != tracks[j].Priority {
			return tracks[i].Priority < tracks[j].Priority
		}
		return out[i] < out[j]
	})
	return out
}
