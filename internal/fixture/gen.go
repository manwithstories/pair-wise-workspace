// Package fixture generates the deterministic demo data: multi-bitrate
// timed records with node clocks, drop-frame timecodes, VFR frame durations
// and keyframe marks, plus the WebVTT subtitle source. Everything derives
// from the seed; no external files are referenced.
package fixture

import (
	"fmt"
	"math/rand"

	"relaycheck/internal/clock"
)

const (
	Segments     = 8 // segments per rendition
	FramesPerSeg = 60
	TargetSec    = 2 // exact segment duration in program seconds
	FrameTotal   = Segments*FramesPerSeg + 1
)

// Rendition describes one demo representation.
type Rendition struct {
	Name       string
	Bandwidth  uint32
	Resolution string
}

// Renditions are the three demo bitrates.
var Renditions = []Rendition{
	{"v0", 800000, "640x360"},
	{"v1", 1500000, "1280x720"},
	{"v2", 3000000, "1920x1080"},
}

// FPS is the demo frame rate: 30000/1001 with SMPTE drop-frame timecodes.
var FPS = clock.FPS2997

// StartTimecode is 8 seconds before midnight so the stream wraps at 00:00:00.
const StartTimecode = "23:59:52;00"

// FrameDuration returns the exact VFR duration of frame j within a segment:
// 59 frames of 1001/30000 s plus one of 941/30000 s sum to exactly 2 s.
func FrameDuration(j int64) clock.Rational {
	if j == FramesPerSeg-1 {
		return clock.R(941, 30000)
	}
	return clock.R(1001, 30000)
}

// ProgramTime maps an absolute frame index to exact program seconds.
func ProgramTime(frame int64) clock.Rational {
	seg := frame / FramesPerSeg
	j := frame % FramesPerSeg
	t := clock.R(TargetSec*seg, 1)
	for k := int64(0); k < j; k++ {
		t = t.Add(FrameDuration(k))
	}
	return t
}

// StartFrame is the timecode label of frame 0 within the drop-frame day.
func StartFrame() int64 {
	tc, err := clock.ParseTimecode(StartTimecode, FPS)
	if err != nil {
		panic(err)
	}
	return tc.Frame
}

// NodeClock returns the node monotonic reading (ns) for a frame: nominal
// rate plus 25 ppm drift, plus an injected 250 ms jump from segment 3 when
// driftWrap is set.
func NodeClock(frame int64, driftWrap bool) int64 {
	t := ProgramTime(frame)
	// ns = t * 1e9 * (1 + 25e-6), computed exactly then truncated.
	ns := t.Mul(clock.R(1_000_000_000*1000025, 1_000_000))
	v := ns.Num / ns.Den
	if driftWrap && frame >= 3*FramesPerSeg {
		v += 250_000_000
	}
	return v
}

// FramePayload returns 32 deterministic payload bytes for a frame.
func FramePayload(seed int64, rend int, frame int64) []byte {
	r := rand.New(rand.NewSource(seed*1_000_003 + int64(rend)*10_000_019 + frame))
	b := make([]byte, 32)
	r.Read(b)
	return b
}

// CutBoundaries returns segment boundaries including 0: 0, 2, ..., 16.
func CutBoundaries() []clock.Rational {
	b := make([]clock.Rational, Segments+1)
	for i := range b {
		b[i] = clock.R(TargetSec*int64(i), 1)
	}
	return b
}

// SubtitleSource builds the WebVTT source. When truncate is set, cue 5's
// end timestamp is truncated mid-token to exercise bad-timestamp recovery.
func SubtitleSource(truncate bool) string {
	src := "WEBVTT\n"
	for i := 0; i < 13; i++ {
		start := clock.R(500+1250*int64(i), 1000)
		end := start.Add(clock.R(1500, 1000))
		endStr := VTTTime(end)
		if truncate && i == 5 {
			endStr = "00:00:0" // truncated timestamp
		}
		src += fmt.Sprintf("\n%s --> %s\ncue %d\n", VTTTime(start), endStr, i)
	}
	return src
}

// VTTTime renders exact program seconds as a VTT timestamp.
func VTTTime(t clock.Rational) string {
	ms := t.Mul(clock.R(1000, 1))
	total := ms.Num / ms.Den
	return fmt.Sprintf("%02d:%02d:%02d.%03d",
		total/3_600_000, (total/60_000)%60, (total/1000)%60, total%1000)
}
