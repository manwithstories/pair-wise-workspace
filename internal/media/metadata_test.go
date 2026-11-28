package media

import (
	"errors"
	"testing"
)

func TestRationalToUsExact(t *testing.T) {
	// 90 kHz MXF-style time base: 90000 ticks == 1 s == 1_000_000 us.
	r, err := NewRational(1, 90000)
	if err != nil {
		t.Fatalf("NewRational: %v", err)
	}
	cases := []struct {
		ticks int64
		want  int64
	}{
		{0, 0},
		{90000, 1_000_000},
		{45000, 500_000},
		{1, 11}, // floor(1_000_000/90000) = 11
		{9000, 100_000},
	}
	for _, c := range cases {
		got, ok := r.ToUs(c.ticks)
		if !ok || got != c.want {
			t.Errorf("ToUs(%d) = (%d,%v), want %d", c.ticks, got, ok, c.want)
		}
	}
}

func TestRationalRoundTripNoDrift(t *testing.T) {
	r, _ := NewRational(1, 48000) // audio sample base
	for _, us := range []int64{0, 1, 1000, 1_000_000, 1234567, 86_400_000_000} {
		ticks, ok := r.FromUs(us)
		if !ok {
			t.Fatalf("FromUs(%d) overflow", us)
		}
		back, ok := r.ToUs(ticks)
		if !ok {
			t.Fatalf("ToUs overflow for %d", ticks)
		}
		// Rounding may differ by at most one tick (≈20.8us), never accumulate.
		if d := back - us; d > 21 || d < -21 {
			t.Errorf("round trip drift at %d: got %d (delta %d)", us, back, d)
		}
	}
}

func TestRescaleOverflow(t *testing.T) {
	// Upscaling base (1/48000 -> 1/90000 multiplies by 1.875) so a huge
	// timestamp genuinely cannot fit int64 after rescale.
	from, _ := NewRational(1, 48000)
	to, _ := NewRational(1, 90000)
	// 9e18 * 1.875 overflows int64 even though the input itself still fits.
	huge := int64(9_000_000_000_000_000_000)
	if _, ok := Rescale(huge, from, to); ok {
		t.Fatal("expected overflow to be reported, not wrapped")
	}
	// In-range conversion must still succeed exactly.
	if v, ok := Rescale(48000, from, to); !ok || v != 90000 {
		t.Fatalf("rescale 48000 -> %d (%v), want 90000", v, ok)
	}
	bad := Rational{Num: 1, Den: 0}
	if _, ok := bad.ToUs(10); ok {
		t.Fatal("invalid time base must fail conversion")
	}
}

func TestAddUsOverflow(t *testing.T) {
	if _, ok := AddUs(1<<62, 1<<62); ok {
		t.Fatal("expected overflow")
	}
	if v, ok := AddUs(100, -50); !ok || v != 50 {
		t.Fatalf("AddUs normal case failed: %d %v", v, ok)
	}
}

func TestNewRationalNormalizes(t *testing.T) {
	r, err := NewRational(-2, -4)
	if err != nil {
		t.Fatal(err)
	}
	if r.Num != 1 || r.Den != 2 {
		t.Fatalf("got %s, want 1/2", r)
	}
	if _, err := NewRational(1, 0); err == nil {
		t.Fatal("zero denominator must error")
	}
}

func TestStructuredErrorProvenance(t *testing.T) {
	base := NewError(StageNormalize, KindInvalidCrop, "crop outside frame")
	enriched := base.WithOffset(4096).WithRange(TimeRange{StartUs: 100, EndUs: 200})
	if enriched.ByteOff != 4096 || enriched.Track != -1 {
		t.Fatalf("builder lost fields: %+v", enriched)
	}
	wrapped := WrapError(StageSilence, KindCorrupt, "decode failed", enriched)
	var se *Error
	if !errors.As(wrapped, &se) || se.Kind != KindCorrupt {
		t.Fatal("errors.As did not recover structured error")
	}
	if !errors.Is(wrapped, enriched) {
		t.Fatal("Unwrap chain broken")
	}
	if se.ByteOff != 4096 || se.Range.StartUs != 100 {
		t.Fatalf("provenance lost across wrap: %+v", se)
	}
}

func TestOriginPrecedence(t *testing.T) {
	if OriginTrack.Precedence() <= OriginContainer.Precedence() ||
		OriginContainer.Precedence() <= OriginInferred.Precedence() {
		t.Fatal("precedence order violated")
	}
}
