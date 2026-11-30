package clock

import "testing"

func TestConversions(t *testing.T) {
	if got := TicksToMillis(90000); got != 1000 {
		t.Fatalf("TicksToMillis(90000) = %d, want 1000", got)
	}
	if got := SecondsToTicks(2.5); got != 225000 {
		t.Fatalf("SecondsToTicks(2.5) = %d, want 225000", got)
	}
	if got := MillisToTicks(1000); got != 90000 {
		t.Fatalf("MillisToTicks(1000) = %d, want 90000", got)
	}
	if got := TicksToSeconds(45000); got != 0.5 {
		t.Fatalf("TicksToSeconds(45000) = %v, want 0.5", got)
	}
}

func TestUnwrapForward(t *testing.T) {
	u := NewUnwapper()
	v, back := u.Unwrap(1000)
	if v != 1000 || back {
		t.Fatalf("first sample: v=%d back=%v", v, back)
	}
	v, back = u.Unwrap(2000)
	if v != 2000 || back {
		t.Fatalf("second sample: v=%d back=%v", v, back)
	}
	if u.Wraps() != 0 {
		t.Fatalf("wraps = %d, want 0", u.Wraps())
	}
}

func TestUnwrapWrap33Bit(t *testing.T) {
	u := NewUnwapper()
	high := WrapModulus - 9000 // near the ceiling
	v, _ := u.Unwrap(high)
	if v != high {
		t.Fatalf("first = %d, want %d", v, high)
	}
	// Advance 18000 ticks across the wrap boundary.
	v, back := u.Unwrap(9000)
	want := high + 18000
	if v != want {
		t.Fatalf("wrapped value = %d, want %d", v, want)
	}
	if back {
		t.Fatal("forward wrap must not be flagged backwards")
	}
	if u.Wraps() != 1 {
		t.Fatalf("wraps = %d, want 1", u.Wraps())
	}
}

func TestUnwrapBackwards(t *testing.T) {
	u := NewUnwapper()
	u.Unwrap(5_000_000)
	v, back := u.Unwrap(4_000_000)
	if !back {
		t.Fatal("regression must be flagged backwards")
	}
	if v != 4_000_000 {
		t.Fatalf("regressed value = %d, want 4000000", v)
	}
}

func TestDriftPPM(t *testing.T) {
	u := NewUnwapper()
	u.Unwrap(0)
	u.Unwrap(90000)
	// Encoder advances 90090 ticks for every nominal 90000: +1000 ppm.
	u.AddDriftObservation(90090, 90000)
	u.AddDriftObservation(180180, 180000)
	if got := u.DriftPPM(); got != 1000 {
		t.Fatalf("DriftPPM = %d, want 1000", got)
	}
}

func TestDriftPPMNoData(t *testing.T) {
	u := NewUnwapper()
	if got := u.DriftPPM(); got != 0 {
		t.Fatalf("DriftPPM with no data = %d, want 0", got)
	}
}
