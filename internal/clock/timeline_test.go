package clock

import (
	"testing"

	"github.com/clearliu/archivectl/internal/fault"
)

func TestNewRejectsBadRate(t *testing.T) {
	for _, r := range []uint32{0, 400000} {
		if _, err := New(r); err == nil || fault.KindOf(err) != fault.KindFormat {
			t.Fatalf("rate %d: want format error, got %v", r, err)
		}
	}
}

func TestMicrosExactAtCommonRates(t *testing.T) {
	cases := []struct {
		rate   uint32
		n      int64
		micros int64
	}{
		{48000, 48, 1000},
		{48000, 48000, 1_000_000},
		{48000, 1, 21}, // 20.833... rounds to 21
		{44100, 44100, 1_000_000},
		{44100, 441, 10000},
		{44100, 1, 23}, // 22.68 -> 23
		{48000, 0, 0},
	}
	for _, c := range cases {
		tl, err := New(c.rate)
		if err != nil {
			t.Fatal(err)
		}
		if got := tl.Micros(c.n); got != c.micros {
			t.Fatalf("rate=%d n=%d: micros=%d want %d", c.rate, c.n, got, c.micros)
		}
	}
}

func TestMicrosWholeFileIsExact(t *testing.T) {
	// 3.5 s at 44.1 kHz must land on exactly 3_500_000 us.
	tl, _ := New(44100)
	if got := tl.Micros(int64(44100) * 7 / 2); got != 3_500_000 {
		t.Fatalf("micros=%d", got)
	}
}

func TestRateConversionIsRational(t *testing.T) {
	tl, _ := New(48000)
	// one second of 44.1 kHz material is one second at 48 kHz.
	if got, _ := tl.SamplesAt(44100, 44100); got != 48000 {
		t.Fatalf("1s 44.1k -> %d want 48000", got)
	}
	if got, _ := tl.SamplesAt(44100, 22050); got != 24000 {
		t.Fatalf("0.5s 44.1k -> %d want 24000", got)
	}
	// 48 kHz identity is exact, including odd indexes.
	if got, _ := tl.SamplesAt(48000, 12345); got != 12345 {
		t.Fatalf("identity -> %d", got)
	}
	if _, err := tl.SamplesAt(0, 10); err == nil {
		t.Fatal("zero source rate must fail")
	}
}

func TestConvertRangeKeepsAdjacency(t *testing.T) {
	tl, _ := New(48000)
	src := uint32(44100)
	const frames = 44100
	// Walk in 1000-sample slices and ensure no gaps or overlaps appear.
	var prevEnd int64
	for start := int64(0); start < frames; start += 1000 {
		end := start + 1000
		if end > frames {
			end = frames
		}
		s, e, err := tl.ConvertRange(src, start, end)
		if err != nil {
			t.Fatal(err)
		}
		if start > 0 && s != prevEnd {
			t.Fatalf("range [%d,%d) starts at %d but previous ended at %d", start, end, s, prevEnd)
		}
		prevEnd = e
	}
	if prevEnd != 48000 {
		t.Fatalf("full file maps to %d frames want 48000", prevEnd)
	}
}

func TestStepMatchesBigInt(t *testing.T) {
	tl, _ := New(48000)
	st, err := NewStep(44100, 48000)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range []int64{0, 1, 147, 44100, 88200, 12345678} {
		want, _ := tl.SamplesAt(44100, i)
		if got := st.Apply(i); got != want {
			t.Fatalf("step(%d)=%d want %d", i, got, want)
		}
	}
}

func TestFramesForDurationRoundsUp(t *testing.T) {
	if n, _ := FramesForDuration(48000, 1_000_000); n != 48000 {
		t.Fatalf("1s -> %d", n)
	}
	// 1 us at 48 kHz is 0.048 frames -> one frame so nothing is dropped.
	if n, _ := FramesForDuration(48000, 1); n != 1 {
		t.Fatalf("1us -> %d", n)
	}
	if _, err := FramesForDuration(0, 5); err == nil {
		t.Fatal("zero rate must fail")
	}
}
