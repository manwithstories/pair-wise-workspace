package clock

import "testing"

func TestParseTimecodeAllRates(t *testing.T) {
	cases := []struct {
		tc   string
		fps  Rational
		drop bool
		want int64
	}{
		{"00:00:00:00", FPS24, false, 0},
		{"01:00:00:00", FPS24, false, 24 * 3600},
		{"00:01:00:00", FPS25, false, 25 * 60},
		{"00:01:00:00", FPS30, false, 1800},
		{"00:01:00:00", FPS2997, false, 1800},
		// Drop-frame: labels 00 and 01 vanish at each minute except %10.
		{"00:01:00;02", FPS2997, true, 1800 - 2 + 2},
		{"00:10:00;00", FPS2997, true, 10*60*30 - 9*2},
		{"01:00:00;00", FPS2997, true, 3600*30 - 2*(60-6)},
	}
	for _, c := range cases {
		got, err := ParseTimecode(c.tc, c.fps)
		if err != nil {
			t.Fatalf("ParseTimecode(%q): %v", c.tc, err)
		}
		if got.Frame != c.want || got.Drop != c.drop {
			t.Errorf("ParseTimecode(%q) = %d drop=%v, want %d drop=%v",
				c.tc, got.Frame, got.Drop, c.want, c.drop)
		}
	}
}

func TestDroppedLabelRejected(t *testing.T) {
	if _, err := ParseTimecode("00:01:00;00", FPS2997); err == nil {
		t.Fatal("expected error for dropped frame label")
	}
	if _, err := ParseTimecode("00:01:00;00", FPS24); err == nil {
		t.Fatal("expected error: drop-frame unsupported at 24fps")
	}
}

func TestTimecodeRoundTrip(t *testing.T) {
	fpd := FramesPerDay(FPS2997, true)
	if fpd != 2589408 {
		t.Fatalf("frames per day = %d, want 2589408", fpd)
	}
	for _, frame := range []int64{0, 1, 1797, 1799, 1800, 1801, 17982, 107892, fpd - 1} {
		s := FormatTimecode(frame, FPS2997, true)
		back, err := ParseTimecode(s, FPS2997)
		if err != nil {
			t.Fatalf("round trip %d (%q): %v", frame, s, err)
		}
		if back.Frame != frame {
			t.Errorf("round trip %d -> %q -> %d", frame, s, back.Frame)
		}
	}
}

func TestRationalExactnessNoFloatDrift(t *testing.T) {
	// Sum 30000/1001-frame durations over a full day of frames; the exact
	// rational result must hold with zero accumulated error.
	step := FrameDuration(FPS2997)
	total := R(0, 1)
	for i := int64(0); i < 2589408; i++ {
		total = total.Add(step)
	}
	want := R(2589408*1001, 30000)
	if total != want {
		t.Fatalf("accumulated %s, want %s", total, want)
	}
}

func TestNegativeOffsetAndWrap(t *testing.T) {
	u := NewUnwrapper(FPS2997, true)
	fpd := FramesPerDay(FPS2997, true)
	// Start 10 frames before midnight, cross the wrap, then go back.
	if got := u.Unwrap(fpd - 10); got != fpd-10 {
		t.Fatalf("first unwrap = %d", got)
	}
	if got := u.Unwrap(5); got != fpd+5 {
		t.Fatalf("wrap forward = %d, want %d", got, fpd+5)
	}
	if got := u.Unwrap(fpd - 5); got != fpd-5 {
		t.Fatalf("wrap backward = %d, want %d", got, fpd-5)
	}
	// Negative offset: unwrap backwards across the origin.
	u2 := NewUnwrapper(FPS24, false)
	u2.Unwrap(3)
	if got := u2.Unwrap(FramesPerDay(FPS24, false) - 2); got != -2 {
		t.Fatalf("negative unwrap = %d, want -2", got)
	}
}

func TestDriftEstimationAndReanchor(t *testing.T) {
	// 25 ppm fast node clock, threshold 50ms.
	est := NewDriftEstimator("edge-1", "v0", 8, R(1, 20), 1_000_000_000)
	var tick int64 = 1_000_000 // 1ms per sample
	for i := int64(0); i < 8; i++ {
		prog := R(i*1_000_000*1000025, 1_000_000_000_000_000) // 25ppm fast
		if est.Observe(Sample{NodeClock: i * tick, Program: prog}) {
			t.Fatalf("unexpected discontinuity at sample %d", i)
		}
	}
	if ppm := est.DriftPPM(); ppm != 25 {
		t.Fatalf("drift = %d ppm, want 25", ppm)
	}
	// A 500ms jump must be flagged with source attribution and re-anchor.
	jumped := est.Observe(Sample{NodeClock: 8 * tick, Program: R(508, 1000).Add(R(8_000_000, 1_000_000_000))})
	if !jumped {
		t.Fatal("expected discontinuity on 500ms jump")
	}
	if len(est.Discontinuities) != 1 {
		t.Fatalf("discontinuities = %d, want 1", len(est.Discontinuities))
	}
	d := est.Discontinuities[0]
	if d.Node != "edge-1" || d.Track != "v0" || d.Code != "CLOCK_JUMP" {
		t.Errorf("bad attribution: %+v", d)
	}
	if est.Reanchors != 1 {
		t.Errorf("reanchors = %d, want 1", est.Reanchors)
	}
	// After re-anchor, samples continuing from the jump are accepted.
	if est.Observe(Sample{NodeClock: 9 * tick, Program: R(509, 1000).Add(R(9_000_000, 1_000_000_000))}) {
		t.Error("discontinuity after re-anchor")
	}
	if len(est.samples) > est.window {
		t.Errorf("window exceeded: %d > %d", len(est.samples), est.window)
	}
}
