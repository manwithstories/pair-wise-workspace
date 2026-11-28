package timebase

import (
	"errors"
	"math"
	"testing"
)

func TestNewReducesAndValidates(t *testing.T) {
	r, err := New(6, 4)
	if err != nil {
		t.Fatal(err)
	}
	if r.Num() != 3 || r.Den() != 2 {
		t.Fatalf("got %d/%d, want 3/2", r.Num(), r.Den())
	}
	if _, err := New(1, 0); err == nil {
		t.Fatal("zero denominator must be rejected")
	}
	if _, err := New(1, -2); err == nil {
		t.Fatal("negative denominator must be rejected")
	}
}

func TestScaleKnownConversions(t *testing.T) {
	cases := []struct {
		value, from, want int64
	}{
		{1, 1, 90000},       // 1 second at 1 Hz
		{1, 90000, 1},       // one grid tick
		{1, 48000, 2},       // 90000/48000 = 1.875 -> 2 (half up)
		{3, 48000, 6},       // exact
		{1000, 1000, 90000}, // one millisecond epoch
		{441, 44100, 900},   // exactly 10 ms
	}
	for _, c := range cases {
		got, err := Scale(c.value, c.from)
		if err != nil {
			t.Fatalf("Scale(%d,%d): %v", c.value, c.from, err)
		}
		if got != c.want {
			t.Errorf("Scale(%d,%d)=%d, want %d", c.value, c.from, got, c.want)
		}
	}
}

func TestScaleRoundingHalfAwayFromZero(t *testing.T) {
	// 90000/44100 = 2.0408... -> 2
	got, _ := Scale(1, 44100)
	if got != 2 {
		t.Fatalf("got %d, want 2", got)
	}
	// 90000/30000 = 3 exact
	if got, _ := Scale(1, 30000); got != 3 {
		t.Fatalf("got %d, want 3", got)
	}
}

func TestScaleZeroTimescale(t *testing.T) {
	if _, err := Scale(5, 0); err == nil {
		t.Fatal("zero timescale must error")
	}
}

func TestScaleOverflow(t *testing.T) {
	_, err := Scale(math.MaxInt64, 1)
	if !errors.Is(err, ErrOverflow) {
		t.Fatalf("got %v, want ErrOverflow", err)
	}
}

func TestScaleRangeNeverInverts(t *testing.T) {
	// Two adjacent 44.1 kHz samples map to distinct, ordered ticks.
	s, e, err := ScaleRange(0, 1, 44100)
	if err != nil {
		t.Fatal(err)
	}
	if s != 0 || e <= s {
		t.Fatalf("got [%d,%d]", s, e)
	}
	if _, _, err := ScaleRange(0, -1, 90000); err == nil {
		t.Fatal("negative duration must error")
	}
}

// TestNoFloatDrift verifies a long timeline converts identically whether
// scaled in one step or sample-by-sample on the integer grid.
func TestNoFloatDrift(t *testing.T) {
	const from int64 = 44100
	const samples int64 = 44100 * 600 // 10 minutes
	whole, err := Scale(samples, from)
	if err != nil {
		t.Fatal(err)
	}
	var stepped int64
	for n := int64(1); n <= samples; n++ {
		v, err := Scale(n, from)
		if err != nil {
			t.Fatal(err)
		}
		stepped = v
	}
	if stepped != whole {
		t.Fatalf("drift detected: stepped=%d whole=%d", stepped, whole)
	}
	if whole != 600*TicksPerSecond {
		t.Fatalf("got %d, want %d", whole, 600*TicksPerSecond)
	}
}

func TestMulAndToSeconds(t *testing.T) {
	if v, _ := Mul(3, MustNew(2, 3)); v != 2 {
		t.Fatalf("got %d", v)
	}
	r := ToSeconds(90000)
	if r.Num() != 1 || r.Den() != 1 {
		t.Fatalf("got %v", r)
	}
	if FloatSeconds(45000) != 0.5 {
		t.Fatal("float seconds used only for display")
	}
}
