package clock

import (
	"math"
	"testing"
)

func TestNewRejectsBadDenominator(t *testing.T) {
	if _, err := New(1, 0); err == nil {
		t.Fatal("expected error for zero denominator")
	}
	if _, err := New(1, -1); err == nil {
		t.Fatal("expected error for negative denominator")
	}
}

func TestToSamples48k(t *testing.T) {
	// 1 second at 1/48000 timebase -> 48000 samples.
	r := Rational{Num: 1, Den: 48000}
	got, err := r.ToSamples(48000)
	if err != nil {
		t.Fatal(err)
	}
	if got != 48000 {
		t.Fatalf("got %d want 48000", got)
	}
}

func TestToSamplesRoundTrip44100(t *testing.T) {
	// 1024 source ticks at 44.1 kHz mapped to 48 kHz nearest-sample.
	r := Rational{Num: 1, Den: 44100}
	got, err := r.ToSamples(1024)
	if err != nil {
		t.Fatal(err)
	}
	want := int64(math.Round(float64(1024) * 48000 / 44100))
	if got != want {
		t.Fatalf("got %d want %d", got, want)
	}
}

func TestOverflowDetected(t *testing.T) {
	if _, err := Add(math.MaxInt64, 1); err != ErrOverflow {
		t.Fatalf("got %v want ErrOverflow", err)
	}
	r := Rational{Num: 1, Den: 1}
	if _, err := r.ToSamples(math.MaxInt64); err != ErrOverflow {
		t.Fatalf("got %v want ErrOverflow", err)
	}
}

func TestReduce(t *testing.T) {
	got := (Rational{Num: 4, Den: 8}).Reduce()
	if got.Num != 1 || got.Den != 2 {
		t.Fatalf("got %d/%d want 1/2", got.Num, got.Den)
	}
}
