package clock

import (
	"testing"
	"time"
)

func TestRatNormalizationAndArithmetic(t *testing.T) {
	r := NewRat(60000, 2002)
	if r.N != 30000 || r.D != 1001 {
		t.Fatalf("normalize: got %v", r)
	}
	if got := NewRat(-4, 8); got.N != -1 || got.D != 2 {
		t.Fatalf("sign normalize: got %v", got)
	}
	sum := NewRat(1, 3).Add(NewRat(1, 6))
	if sum.N != 1 || sum.D != 2 {
		t.Fatalf("add: got %v", sum)
	}
	if NewRat(1, 3).Cmp(NewRat(1, 2)) != -1 {
		t.Fatal("cmp less")
	}
	if NewRat(2, 4).Cmp(NewRat(1, 2)) != 0 {
		t.Fatal("cmp equal")
	}
}

func TestRatRounding(t *testing.T) {
	cases := []struct {
		r    Rat
		want int64
	}{
		{NewRat(3003, 2), 1502},   // 1501.5 rounds up
		{NewRat(-3003, 2), -1502}, // halves away from zero
		{NewRat(1, 3), 0},
		{NewRat(2, 3), 1},
		{NewRat(7, 1), 7},
	}
	for _, c := range cases {
		if got := c.r.Int(); got != c.want {
			t.Errorf("%v.Int() = %d, want %d", c.r, got, c.want)
		}
	}
}

func TestParseRate(t *testing.T) {
	for _, s := range []string{"24", "25", "30", "30000/1001"} {
		if _, err := ParseRate(s); err != nil {
			t.Errorf("ParseRate(%q): %v", s, err)
		}
	}
	if _, err := ParseRate("60"); err == nil {
		t.Fatal("expected unsupported rate error")
	}
	if _, err := ParseRate("banana"); err == nil {
		t.Fatal("expected parse error")
	}
	if got := Rate2997.String(); got != "30000/1001" {
		t.Fatalf("string: %s", got)
	}
}

func TestFrameConversionsExact(t *testing.T) {
	b := NewBase(Rate2997)
	// 30 frames at 29.97 fps is 1.001s = 90090 ticks.
	if got := b.TicksForFrames(30); got != 90090 {
		t.Fatalf("30 frames ticks = %d", got)
	}
	// 30000 frames at 29.97 fps is 1001 seconds.
	if got := b.TicksForFrames(30000); got != 1001*90000 {
		t.Fatalf("30000 frames ticks = %d", got)
	}
	if got := b.FramesForTicks(1001 * 90000); got != 30000 {
		t.Fatalf("frames for 1001s = %d", got)
	}
	if got := b.TicksForFrames(1); got != 3003 {
		t.Fatalf("one 29.97 frame = %d ticks, want 3003", got)
	}
	b25 := NewBase(Rate25)
	if got := b25.TicksForFrames(1); got != 3600 {
		t.Fatalf("one 25fps frame = %d ticks", got)
	}
}

func TestWrapValue(t *testing.T) {
	b := NewBase(Rate25)
	if got := b.WrapValue(WrapTicks + 90); got != 90 {
		t.Fatalf("wrap value = %d", got)
	}
	if got := b.WrapValue(-1); got != WrapTicks-1 {
		t.Fatalf("negative wrap value = %d", got)
	}
}

func TestUnwrapperWraps(t *testing.T) {
	u := NewUnwrapper(WrapTicks)
	start := WrapTicks - 100
	v, wrapped := u.Unwrap(start)
	if v != start || wrapped {
		t.Fatalf("first sample: %d %v", v, wrapped)
	}
	v, wrapped = u.Unwrap(50)
	if !wrapped {
		t.Fatal("expected wrap detection")
	}
	if want := start + 150; v != want {
		t.Fatalf("unwrapped = %d, want %d", v, want)
	}
	if u.Wraps() != 1 {
		t.Fatalf("wrap count = %d", u.Wraps())
	}
}

func TestUnwrapperOutOfOrder(t *testing.T) {
	u := NewUnwrapper(WrapTicks)
	u.Unwrap(1000)
	v, wrapped := u.Unwrap(500) // reordered packet, not a wrap
	if wrapped {
		t.Fatal("small backward step must not count as wrap")
	}
	if v != 500 {
		t.Fatalf("unwrapped = %d", v)
	}
	if u.Max() != 1000 {
		t.Fatalf("max = %d", u.Max())
	}
	// A duplicate sample must not advance max.
	u.Unwrap(500)
	if u.Max() != 1000 {
		t.Fatalf("max after dup = %d", u.Max())
	}
}

func TestUnwrapperMultipleWraps(t *testing.T) {
	u := NewUnwrapper(WrapTicks)
	var last int64
	for i := int64(0); i < 5; i++ {
		base := (i*1000 + (WrapTicks - 2000)) % WrapTicks
		v, _ := u.Unwrap(base)
		if v < last {
			t.Fatalf("non-monotonic expansion at i=%d: %d < %d", i, v, last)
		}
		last = v
	}
}

func TestSecondsRoundTrip(t *testing.T) {
	b := NewBase(Rate24)
	sec := b.Seconds(90000)
	if sec.N != 1 || sec.D != 1 {
		t.Fatalf("seconds = %v", sec)
	}
	if got := b.Ticks(NewRat(3, 2)); got != 135000 {
		t.Fatalf("ticks = %d", got)
	}
	if b.Rate.FrameSeconds() != NewRat(1, 24) {
		t.Fatal("frame seconds")
	}
}

func TestPPM(t *testing.T) {
	if got := PPM(90000.9, 90000); got != 10 {
		t.Fatalf("ppm = %d", got)
	}
	if got := PPM(1.0002, 1.0); got != 200 {
		t.Fatalf("ppm = %d", got)
	}
}

func TestDurationTicks(t *testing.T) {
	// Sanity: 20 ms tolerance is 1800 ticks.
	if ticks := int64(20*time.Millisecond) * TicksPerSecond / int64(time.Second); ticks != 1800 {
		t.Fatalf("20ms ticks = %d", ticks)
	}
}
