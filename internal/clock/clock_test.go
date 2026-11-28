package clock_test

import (
	"strings"
	"testing"

	"pairflow/internal/clock"
)

func TestRationalIsExactAndNormalized(t *testing.T) {
	cases := []struct {
		num, den int64
		want     string
	}{
		{30000, 1001, "30000/1001"},
		{50, 2, "25"},
		{-4, -8, "1/2"},
		{4, -8, "-1/2"},
		{0, 7, "0"},
	}
	for _, c := range cases {
		r, err := clock.New(c.num, c.den)
		if err != nil {
			t.Fatalf("New(%d,%d): %v", c.num, c.den, err)
		}
		if r.String() != c.want {
			t.Errorf("New(%d,%d) = %s, want %s", c.num, c.den, r, c.want)
		}
	}
	if _, err := clock.New(1, 0); err == nil {
		t.Fatal("zero denominator must be rejected")
	}
}

func TestRationalArithmetic(t *testing.T) {
	half := clock.MustNew(1, 2)
	third := clock.MustNew(1, 3)
	sum, err := half.Add(third)
	if err != nil {
		t.Fatal(err)
	}
	if sum.String() != "5/6" {
		t.Errorf("1/2+1/3 = %s, want 5/6", sum)
	}
	diff, err := half.Sub(third)
	if err != nil {
		t.Fatal(err)
	}
	if diff.String() != "1/6" {
		t.Errorf("1/2-1/3 = %s, want 1/6", diff)
	}
	if half.Cmp(third) != 1 || third.Cmp(half) != -1 || half.Cmp(clock.MustNew(2, 4)) != 0 {
		t.Error("exact comparison mismatch")
	}
}

func TestParseRejectsDecimalApproximations(t *testing.T) {
	for _, s := range []string{"29.97", "23.976", "30000.0/1001"} {
		if _, err := clock.Parse(s); err == nil {
			t.Errorf("Parse(%q) accepted a decimal approximation", s)
		}
	}
	if r, err := clock.Parse("30000/1001"); err != nil || r.String() != "30000/1001" {
		t.Errorf("Parse exact fraction failed: %v %v", r, err)
	}
}

func TestParseRateSupportedSet(t *testing.T) {
	for _, want := range []string{"24", "25", "30", "30000/1001"} {
		r, err := clock.ParseRate(want)
		if err != nil {
			t.Fatalf("ParseRate(%q): %v", want, err)
		}
		if r.String() != want {
			t.Errorf("ParseRate(%q) = %s", want, r)
		}
	}
	for _, bad := range []string{"29.97", "60", "48", "24000/1001", ""} {
		if _, err := clock.ParseRate(bad); err == nil {
			t.Errorf("ParseRate(%q) unexpectedly accepted", bad)
		}
	}
	if clock.Rate2997.TicksPerFrame != 3003 || clock.Rate24.TicksPerFrame != 3750 {
		t.Error("ticks-per-frame mapping is wrong")
	}
}

func TestMixedRatesShareOneTimeline(t *testing.T) {
	// 1001 seconds is an integral frame count at all four rates and an
	// integral tick count at 90 kHz, so a multi-track timeline can align
	// exactly without rounding.
	longest := clock.MustNew(1001, 1)
	ticksPerSecond := clock.TickRate
	want := int64(1001) * ticksPerSecond
	for _, rate := range clock.FrameRates {
		frames := int64(1001) * int64(rate.Nominal)
		if rate.String() == "30000/1001" {
			frames = 30000
		}
		got, err := rate.FrameToTicks(frames)
		if err != nil {
			t.Fatalf("%s: %v", rate, err)
		}
		if got != want {
			t.Errorf("%s over 1001 s = %d ticks, want %d", rate, got, want)
		}
	}
	if _, err := clock.New(longest.Num, longest.Den); err != nil {
		t.Fatal(err)
	}
}

func TestCumulativeFramesNeverDrift(t *testing.T) {
	// Integer accumulation of 3003-tick frames over one hour must equal the
	// exact product; a float accumulator would drift here.
	var total int64
	for i := 0; i < 107892; i++ {
		total += clock.Rate2997.TicksPerFrame
	}
	exact, err := clock.Rate2997.FrameToTicks(107892)
	if err != nil {
		t.Fatal(err)
	}
	if total != exact {
		t.Errorf("accumulated %d, exact %d", total, exact)
	}
	secs := clock.TicksToSeconds(total)
	// 107892 frames at 30000/1001 fps = 3599.99... s; compare exactly
	// against the rational definition.
	frameDur := clock.MustNew(1001, 30000)
	want, err := frameDur.Mul(clock.MustNew(107892, 1))
	if err != nil {
		t.Fatal(err)
	}
	if secs.Cmp(want) != 0 {
		t.Errorf("duration %s != %s", secs, want)
	}
}

func TestTimecodeNonDrop(t *testing.T) {
	tc, err := clock.ParseTimecode("01:02:03:04", clock.Rate25)
	if err != nil {
		t.Fatal(err)
	}
	frames := tc.FrameNumber()
	if frames != (3600+120+3)*25+4 {
		t.Errorf("frame number %d", frames)
	}
	if tc.String() != "01:02:03:04" {
		t.Errorf("String = %s", tc)
	}
	ticks, err := tc.Ticks()
	if err != nil {
		t.Fatal(err)
	}
	if ticks != frames*3600 {
		t.Errorf("ticks %d", ticks)
	}
	back, err := clock.FrameNumberToTimecode(frames, clock.Rate25, false)
	if err != nil || back.String() != "01:02:03:04" {
		t.Errorf("round trip = %v, %v", back, err)
	}
}

func TestTimecodeRejectsIllegalFrames(t *testing.T) {
	if _, err := clock.ParseTimecode("00:00:00:24", clock.Rate24); err == nil {
		t.Error("frame 24 at 24 fps must be rejected")
	}
	if _, err := clock.ParseTimecode("00:00:00:00", clock.Rate30); err != nil {
		t.Errorf("frame 0 at 30 fps rejected: %v", err)
	}
	if _, err := clock.ParseTimecode("00:00:00:30", clock.Rate30); err == nil {
		t.Error("frame 30 at 30 fps must be rejected")
	}
	if _, err := clock.ParseTimecode("00:61:00:00", clock.Rate30); err == nil {
		t.Error("minute 61 must be rejected")
	}
	if _, err := clock.ParseTimecode("-00:00:01:00", clock.Rate30); err == nil {
		t.Error("negative timecode must be rejected")
	}
	if _, err := clock.ParseTimecode("00:00:01", clock.Rate30); err == nil {
		t.Error("non-four-field timecode must be rejected")
	}
}

func TestDropFrameKnownValues(t *testing.T) {
	cases := []struct {
		s      string
		frames int64
	}{
		{"00:00:00;00", 0},
		{"00:00:59;29", 1799},
		{"00:01:00;02", 1800},
		{"00:01:00;00", 0}, // illegal, checked below
		{"00:09:59;29", 17981},
		{"00:10:00;00", 17982},
		{"01:00:00;00", 107892},
	}
	for _, c := range cases {
		tc, err := clock.ParseTimecode(c.s, clock.Rate2997)
		if err != nil {
			if c.s == "00:01:00;00" {
				continue
			}
			t.Fatalf("ParseTimecode(%q): %v", c.s, err)
		}
		if got := tc.FrameNumber(); got != c.frames {
			t.Errorf("%q frame number %d, want %d", c.s, got, c.frames)
		}
		ticks, err := tc.Ticks()
		if err != nil {
			t.Fatalf("%q ticks: %v", c.s, err)
		}
		if ticks != c.frames*3003 {
			t.Errorf("%q ticks %d", c.s, ticks)
		}
	}
}

func TestDropFrameRejectsSkippedLabels(t *testing.T) {
	for _, bad := range []string{"00:01:00;00", "00:01:00;01", "01:41:00;00"} {
		if _, err := clock.ParseTimecode(bad, clock.Rate2997); err == nil {
			t.Errorf("%q must be rejected as a dropped label", bad)
		}
	}
	for _, ok := range []string{"00:10:00;00", "00:20:00;00", "00:01:00;02"} {
		if _, err := clock.ParseTimecode(ok, clock.Rate2997); err != nil {
			t.Errorf("%q must be accepted: %v", ok, err)
		}
	}
	if _, err := clock.ParseTimecode("00:00:01;00", clock.Rate25); err == nil {
		t.Error("drop notation at 25 fps must be rejected")
	}
}

func TestDropFrameRoundTrip(t *testing.T) {
	for _, f := range []int64{0, 1, 1799, 1800, 17981, 17982, 17999, 18000, 107892, 107893, 360000} {
		tc, err := clock.FrameNumberToTimecode(f, clock.Rate2997, true)
		if err != nil {
			t.Fatalf("frame %d: %v", f, err)
		}
		if tc.FrameNumber() != f {
			t.Errorf("frame %d -> %s -> %d", f, tc, tc.FrameNumber())
		}
	}
}

func TestReversedAndNegativeDurations(t *testing.T) {
	a, _ := clock.ParseTimecode("00:00:05:00", clock.Rate30)
	b, _ := clock.ParseTimecode("00:00:02:00", clock.Rate30)
	if _, err := clock.DurationTicks(a, b); err == nil {
		t.Fatal("reversed span must be rejected")
	}
	dur, err := clock.DurationTicks(b, a)
	if err != nil {
		t.Fatal(err)
	}
	if dur != int64(3*30*3000) {
		t.Errorf("duration %d ticks", dur)
	}
}

func TestTicksToFramesAlignment(t *testing.T) {
	if _, err := clock.TicksToFrames(1, clock.Rate25); err == nil {
		t.Error("non-frame-aligned ticks must be rejected")
	}
	if n, err := clock.TicksToFrames(3600*5, clock.Rate25); err != nil || n != 5 {
		t.Errorf("TicksToFrames = %d, %v", n, err)
	}
}

func TestErrorMessagesCarryContext(t *testing.T) {
	_, err := clock.ParseTimecode("00:00:00:24", clock.Rate24)
	if err == nil || !strings.Contains(err.Error(), "00:00:00:24") {
		t.Errorf("error must echo the offending source token: %v", err)
	}
}
