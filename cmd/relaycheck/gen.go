package main

import (
	"fmt"
	"math/rand"

	"relaycheck/internal/clock"
)

// Deterministic demo fixture. All sample data is generated from the seed;
// no external files are referenced.

const (
	demoSegments   = 8  // segments per rendition
	demoFramesSeg  = 60 // frames per segment (VFR pattern below)
	demoTargetSec  = 2  // exact segment duration in program seconds
	demoFrameTotal = demoSegments*demoFramesSeg + 1
)

type rendition struct {
	name string
	bw   uint32
	res  string
}

var renditions = []rendition{
	{"v0", 800000, "640x360"},
	{"v1", 1500000, "1280x720"},
	{"v2", 3000000, "1920x1080"},
}

var demoFPS = clock.FPS2997 // 30000/1001 with SMPTE drop-frame timecodes

// startTimecode is 8 seconds before midnight so the stream wraps at 00:00:00.
const startTimecode = "23:59:52;00"

// frameDuration returns the exact VFR duration of frame j within a segment:
// 59 frames of 1001/30000 s plus one of 941/30000 s sum to exactly 2 s.
func frameDuration(j int64) clock.Rational {
	if j == demoFramesSeg-1 {
		return clock.R(941, 30000)
	}
	return clock.R(1001, 30000)
}

// programTime maps an absolute frame index to exact program seconds.
func programTime(frame int64) clock.Rational {
	seg := frame / demoFramesSeg
	j := frame % demoFramesSeg
	t := clock.R(demoTargetSec*seg, 1)
	for k := int64(0); k < j; k++ {
		t = t.Add(frameDuration(k))
	}
	return t
}

// startFrame is the timecode label of frame 0 within the drop-frame day.
func startFrame() int64 {
	tc, err := clock.ParseTimecode(startTimecode, demoFPS)
	if err != nil {
		panic(err)
	}
	return tc.Frame
}

// nodeClock returns the node monotonic reading (ns) for a frame: nominal
// rate plus 25 ppm drift, plus an injected 250 ms jump from segment 3 when
// driftWrap is set.
func nodeClock(frame int64, driftWrap bool) int64 {
	t := programTime(frame)
	// ns = t * 1e9 * (1 + 25e-6), computed exactly then truncated.
	ns := t.Mul(clock.R(1_000_000_000*1000025, 1_000_000))
	v := ns.Num / ns.Den
	if driftWrap && frame >= 3*demoFramesSeg {
		v += 250_000_000
	}
	return v
}

// framePayload returns 32 deterministic payload bytes for a frame.
func framePayload(seed int64, rend int, frame int64) []byte {
	r := rand.New(rand.NewSource(seed*1_000_003 + int64(rend)*10_000_019 + frame))
	b := make([]byte, 32)
	r.Read(b)
	return b
}

// cutTimes returns the 8 common cut points: 2, 4, ..., 16 seconds.
func cutTimes() []clock.Rational {
	cuts := make([]clock.Rational, demoSegments)
	for i := range cuts {
		cuts[i] = clock.R(demoTargetSec*int64(i+1), 1)
	}
	return cuts
}

// cutBoundaries returns segment boundaries including 0: 0, 2, ..., 16.
func cutBoundaries() []clock.Rational {
	b := make([]clock.Rational, demoSegments+1)
	for i := range b {
		b[i] = clock.R(demoTargetSec*int64(i), 1)
	}
	return b
}

// subtitleSource builds the WebVTT source. When truncate is set, cue 5's
// end timestamp is truncated mid-token to exercise bad-timestamp recovery.
func subtitleSource(truncate bool) string {
	src := "WEBVTT\n"
	for i := 0; i < 13; i++ {
		start := clock.R(500+1250*int64(i), 1000)
		end := start.Add(clock.R(1500, 1000))
		endStr := vttTime(end)
		if truncate && i == 5 {
			endStr = "00:00:0" // truncated timestamp
		}
		src += fmt.Sprintf("\n%s --> %s\ncue %d\n", vttTime(start), endStr, i)
	}
	return src
}

func vttTime(t clock.Rational) string {
	ms := t.Mul(clock.R(1000, 1))
	total := ms.Num / ms.Den
	return fmt.Sprintf("%02d:%02d:%02d.%03d",
		total/3_600_000, (total/60_000)%60, (total/1000)%60, total%1000)
}
