package render

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"sort"

	"pairflow/internal/timeline"
)

// bytesBuffer avoids importing bytes in frame.go for a single use.
type bytesBuffer = bytes.Buffer

// Sum returns the lowercase hex SHA-256 of data.
func Sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// DecodePNG parses encoded frame bytes, used by cache integrity checks.
func DecodePNG(data []byte) (image.Image, error) {
	return png.Decode(bytes.NewReader(data))
}

// Stats aggregates the delivery-level pixel and frame statistics.
type Stats struct {
	Frames         int    `json:"frames"`
	FramesWithCues int    `json:"frames_with_cues"`
	EmptyFrames    int    `json:"empty_frames"`
	ClippedFrames  int    `json:"clipped_frames"`
	Clipped        int    `json:"clipped"`
	ChangedPixels  int64  `json:"changed_pixels"`
	TotalBytes     int64  `json:"total_bytes"`
	FrameBytes     int64  `json:"frame_bytes"`
	UniqueImages   int    `json:"unique_images"`
	FirstFrameSHA  string `json:"first_frame_sha256"`
	LastFrameSHA   string `json:"last_frame_sha256"`
	CoverageTicks  int64  `json:"coverage_ticks"`
	Duration       int64  `json:"timeline_duration_ticks"`
}

// Accumulator folds per-frame results into Stats. It also computes changed
// pixels against the previous empty baseline frame: the first frame with
// cues is diffed against a clean canvas, and each later frame is diffed
// against the last frame, so a re-run yields the same total exactly.
type Accumulator struct {
	stats       Stats
	prev        *image.NRGBA
	baseline    *image.NRGBA
	hasBaseline bool
	seen        map[string]struct{}
}

// NewAccumulator seeds an empty accumulator with the timeline duration.
func NewAccumulator(duration int64, spec timeline.FrameSpec) *Accumulator {
	return &Accumulator{
		stats:    Stats{Duration: duration},
		baseline: Canvas(spec),
		seen:     map[string]struct{}{},
	}
}

// Add folds one rendered frame into the running statistics.
func (a *Accumulator) Add(f Frame) {
	a.stats.Frames++
	if f.Empty {
		a.stats.EmptyFrames++
	} else {
		a.stats.FramesWithCues++
	}
	if f.ClipPixels > 0 {
		a.stats.ClippedFrames++
		a.stats.Clipped += f.ClipPixels
	}
	a.stats.FrameBytes += int64(f.Bytes)
	a.stats.TotalBytes += int64(f.Bytes)
	if a.stats.FirstFrameSHA == "" {
		a.stats.FirstFrameSHA = f.SHA256
	}
	a.stats.LastFrameSHA = f.SHA256
	a.seen[f.SHA256] = struct{}{}

	// Changed pixels are measured against the clean canvas, not the
	// previous frame, so the value is position-independent and a resumed
	// run reproduces it exactly.
	changed := ChangedPixels(a.baseline, f.Image)
	a.stats.ChangedPixels += int64(changed)
	a.prev = f.Image
	if f.ActiveCues > 0 {
		a.stats.CoverageTicks += int64(f.ActiveCues)
	}
}

// Stats returns the folded counters.
func (a *Accumulator) Stats() Stats {
	s := a.stats
	s.UniqueImages = len(a.seen)
	return s
}

// ChangedPixels counts pixels whose RGB differs between two images of the
// same size. Alpha is ignored because every delivery frame is opaque.
func ChangedPixels(a, b *image.NRGBA) int {
	if a == nil || b == nil {
		return 0
	}
	if a.Bounds() != b.Bounds() {
		return a.Bounds().Dx() * a.Bounds().Dy()
	}
	w, h := a.Bounds().Dx(), a.Bounds().Dy()
	n := 0
	for y := 0; y < h; y++ {
		i := a.PixOffset(0, y)
		j := b.PixOffset(0, y)
		for x := 0; x < w*4; x += 4 {
			if a.Pix[i+x] != b.Pix[j+x] ||
				a.Pix[i+x+1] != b.Pix[j+x+1] ||
				a.Pix[i+x+2] != b.Pix[j+x+2] {
				n++
			}
		}
	}
	return n
}

// Bitrate derives the delivered bitrate from the byte total and the exact
// timeline duration. The result is bits per second as an exact ratio; the
// percentage delta is presentation-only.
func Bitrate(totalBytes int64, durationTicks int64) (bitsPerSecond float64, err error) {
	if durationTicks <= 0 {
		return 0, fmt.Errorf("render: timeline duration %d ticks is not positive", durationTicks)
	}
	seconds := float64(durationTicks) / 90000.0
	return float64(totalBytes) * 8 / seconds, nil
}

// DeltaPct reports (actual-target)/target*100. It is presentation-only;
// the acceptance gate compares exact integers instead.
func DeltaPct(actual, target int64) float64 {
	if target == 0 {
		return 0
	}
	return float64(actual-target) / float64(target) * 100
}

// Clip keeps a frame summary for the manifest without retaining its image.
type Summary struct {
	Index         int    `json:"index"`
	FrameNumber   int64  `json:"frame_number"`
	PTS           int64  `json:"pts_ticks"`
	SHA256        string `json:"sha256"`
	Bytes         int    `json:"bytes"`
	ActiveCues    int    `json:"active_cues"`
	Empty         bool   `json:"empty"`
	ClipPixels    int    `json:"clip_pixels"`
	ChangedPixels int    `json:"changed_pixels"`
}

// Summaries sorts frame summaries by index, making manifest output stable.
func Summaries(frames []Summary) []Summary {
	out := make([]Summary, len(frames))
	copy(out, frames)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}
