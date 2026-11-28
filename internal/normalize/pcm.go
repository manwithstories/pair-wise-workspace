// Package normalize converts recovered canonical PCM into the delivery
// profile while preserving the single source-frame timeline.
//
// The input is the canonical interleaved buffer produced by recover: one
// integer sample per channel per source frame.  Normalize applies the channel
// map, resamples to the target rate by rational phase accumulation and
// quantizes to the target bit depth.  Every output frame carries its source
// frame index, so segmentation and fingerprints can describe boundaries on
// the original sample grid even though the delivery rate differs.
package normalize

import (
	"fmt"
	"math"

	"github.com/clearliu/archivectl/internal/fault"
)

// MaxOutputBytes bounds the normalized render held in memory.
const MaxOutputBytes int64 = 512 << 20

// Config is the delivery profile plus the reconciled mapping.
type Config struct {
	SourceRate uint32
	SourceBits int
	SourceChan int
	TargetRate uint32
	TargetBits int
	TargetChan int
	ChannelMap []int // source channel -> target channel; length == SourceChan
	// PeakCeiling is the absolute sample value treated as clipping.  Zero
	// derives a full-scale ceiling from TargetBits.
	PeakCeiling int64
}

// Frame is one normalized output frame.  SourceIndex is the source-timeline
// frame nearest this output frame's phase.
type Frame struct {
	SourceIndex int64
	Samples     []int32
}

// Result is the normalized delivery render.
type Result struct {
	Rate         uint32
	Bits         int
	Channels     int
	Frames       []Frame
	SourceRate   uint32
	SourceFrames int64
	ClipFrames   int64
	// Discontinuities lists output frame indexes where the phase advance
	// straddled more than one source frame (i.e. actual downsampling).  The
	// archive reports them rather than pretending a filter was applied.
	Discontinuities int64
}

// FullScale returns the positive full-scale value for a bit depth.
func FullScale(bits int) int64 {
	return int64(1)<<(bits-1) - 1
}

// Normalize applies the channel map, resamples and quantizes.  It never clips
// silently: a frame exceeding the ceiling is counted and clamped, and the
// caller decides whether that fails the run.
func Normalize(samples []int32, cfg Config) (*Result, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if len(samples)%cfg.SourceChan != 0 {
		return nil, fault.Formatf("normalize", "sample count %d is not a multiple of %d channels", len(samples), cfg.SourceChan)
	}
	srcFrames := int64(len(samples) / cfg.SourceChan)
	ceiling := cfg.PeakCeiling
	if ceiling == 0 {
		ceiling = FullScale(cfg.TargetBits)
	}
	outFrames := resampleCount(srcFrames, cfg.SourceRate, cfg.TargetRate)
	if int64(outFrames)*int64(cfg.TargetChan)*4 > MaxOutputBytes {
		return nil, fault.Formatf("normalize", "normalized render would exceed memory limit")
	}

	res := &Result{
		Rate: cfg.TargetRate, Bits: cfg.TargetBits, Channels: cfg.TargetChan,
		SourceRate: cfg.SourceRate, SourceFrames: srcFrames,
		Frames: make([]Frame, 0, outFrames),
	}
	if srcFrames == 0 {
		return res, nil
	}
	srcScale := float64(int64(1) << (cfg.SourceBits - 1))
	dstScale := float64(int64(1) << (cfg.TargetBits - 1))
	gain := dstScale / srcScale
	// step is the source-frame advance per output frame in 1<<32 fixed point.
	step := (uint64(cfg.SourceRate) << 32) / uint64(cfg.TargetRate)
	if step == 0 {
		step = 1
	}
	acc := uint64(0)
	var prevSrc int64 = -1
	for i := 0; i < outFrames; i++ {
		srcIdx := int64(acc >> 32)
		if srcIdx >= srcFrames {
			srcIdx = srcFrames - 1
		}
		if prevSrc >= 0 && srcIdx > prevSrc+1 {
			res.Discontinuities += srcIdx - prevSrc - 1
		}
		prevSrc = srcIdx
		out := make([]int32, cfg.TargetChan)
		clip := false
		for sc := 0; sc < cfg.SourceChan; sc++ {
			v := float64(samples[srcIdx*int64(cfg.SourceChan)+int64(sc)]) * gain
			if v > float64(ceiling) {
				v = float64(ceiling)
				clip = true
			} else if v < -float64(ceiling)-1 {
				v = -float64(ceiling) - 1
				clip = true
			}
			out[cfg.ChannelMap[sc]] = int32(math.Round(v))
		}
		if clip {
			res.ClipFrames++
		}
		res.Frames = append(res.Frames, Frame{SourceIndex: srcIdx, Samples: out})
		acc += step
	}
	return res, nil
}

func (c Config) validate() error {
	stage := "normalize"
	if c.SourceChan < 1 || c.SourceChan > 8 {
		return fault.Formatf(stage, "source channel count %d outside 1..8", c.SourceChan)
	}
	if c.TargetChan < 1 || c.TargetChan > 8 {
		return fault.Formatf(stage, "target channel count %d outside 1..8", c.TargetChan)
	}
	if c.SourceRate == 0 || c.TargetRate == 0 {
		return fault.Formatf(stage, "rates must be non-zero (src=%d dst=%d)", c.SourceRate, c.TargetRate)
	}
	if c.SourceBits != 16 && c.SourceBits != 24 && c.SourceBits != 32 {
		return fault.Formatf(stage, "source bit depth %d unsupported", c.SourceBits)
	}
	if c.TargetBits != 16 && c.TargetBits != 24 && c.TargetBits != 32 {
		return fault.Formatf(stage, "target bit depth %d unsupported", c.TargetBits)
	}
	if len(c.ChannelMap) != c.SourceChan {
		return fault.Formatf(stage, "channel map has %d entries for %d source channels", len(c.ChannelMap), c.SourceChan)
	}
	seen := make([]bool, c.TargetChan)
	for _, t := range c.ChannelMap {
		if t < 0 || t >= c.TargetChan {
			return fault.Formatf(stage, "channel map target %d outside 0..%d", t, c.TargetChan-1)
		}
		if seen[t] {
			return fault.Formatf(stage, "channel map targets channel %d twice", t)
		}
		seen[t] = true
	}
	for i, ok := range seen {
		if !ok {
			return fault.Formatf(stage, "channel map leaves target channel %d unassigned", i)
		}
	}
	return nil
}

// resampleCount returns ceil(srcFrames * targetRate / sourceRate) so the
// head of the source is never dropped.  The trailing partial output frame is
// retained and clamped to the last source frame.
func resampleCount(srcFrames int64, srcRate, dstRate uint32) int {
	if srcFrames <= 0 {
		return 0
	}
	n := (srcFrames*int64(dstRate) + int64(srcRate) - 1) / int64(srcRate)
	if n == 0 {
		n = 1
	}
	if int64(n) > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(n)
}

// Samples returns the flat interleaved delivery samples.
func (r *Result) Samples() []int32 {
	out := make([]int32, 0, len(r.Frames)*r.Channels)
	for _, f := range r.Frames {
		out = append(out, f.Samples...)
	}
	return out
}

// SourceBounds returns the source-frame half-open range covered by output
// frames [start,end).
func (r *Result) SourceBounds(start, end int) (int64, int64) {
	if start < 0 {
		start = 0
	}
	if end > len(r.Frames) {
		end = len(r.Frames)
	}
	if start >= end || start >= len(r.Frames) {
		return 0, 0
	}
	return r.Frames[start].SourceIndex, r.Frames[end-1].SourceIndex + 1
}

// Describe renders a compact profile summary for the terminal.
func (r *Result) Describe() string {
	return fmt.Sprintf("%d Hz / %d-bit / %d ch / %d frames", r.Rate, r.Bits, r.Channels, len(r.Frames))
}
