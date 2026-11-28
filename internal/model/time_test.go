package model

import (
	"errors"
	"math"
	"testing"
)

func TestTicksToNsExact(t *testing.T) {
	cases := []struct {
		ticks int64
		ts    uint32
		want  int64
	}{
		{0, 1000, 0},
		{1, 1000, 1_000_000},
		{1500, 1000, 1_500_000_000},
		{1, 90000, 11111}, // truncated, never rounded
		{90000, 90000, 1_000_000_000},
		{-1, 1000, -1_000_000}, // truncation toward zero
		{7, 3, 2_333_333_333},  // 7 * 1e9 / 3
	}
	for _, c := range cases {
		got, err := TicksToNs(c.ticks, c.ts)
		if err != nil {
			t.Fatalf("TicksToNs(%d,%d): %v", c.ticks, c.ts, err)
		}
		if got != c.want {
			t.Fatalf("TicksToNs(%d,%d)=%d want %d", c.ticks, c.ts, got, c.want)
		}
	}
}

func TestTicksToNsRejectsZeroTimescale(t *testing.T) {
	if _, err := TicksToNs(1, 0); err == nil {
		t.Fatal("expected error for zero timescale")
	}
}

func TestTicksToNsOverflow(t *testing.T) {
	_, err := TicksToNs(math.MaxInt64, 1)
	if !errors.Is(err, ErrOverflow) {
		t.Fatalf("want ErrOverflow, got %v", err)
	}
}

func TestNsToTicksRoundTripWithinOneTick(t *testing.T) {
	for _, ts := range []uint32{1000, 48000, 90000} {
		for _, ticks := range []int64{0, 1, 25, 12345, 987654321} {
			ns, err := TicksToNs(ticks, ts)
			if err != nil {
				t.Fatal(err)
			}
			back, err := NsToTicks(ns, ts)
			if err != nil {
				t.Fatal(err)
			}
			// Truncation is lossy by at most one tick; the round trip must
			// never drift further because no floating point is involved.
			if d := back - ticks; d < -1 || d > 1 {
				t.Fatalf("ts=%d ticks=%d -> ns=%d -> %d (drift %d)", ts, ticks, ns, back, d)
			}
		}
	}
}

func TestMulDivNoFloatAccumulation(t *testing.T) {
	// 0.1s is not representable in binary floating point. Integer ticks
	// accumulated 10000 times must yield exactly 1000 seconds.
	var total int64
	const n = 100_000
	for i := 0; i < n; i++ {
		ns, err := TicksToNs(10, 1000) // exactly 10 ms
		if err != nil {
			t.Fatal(err)
		}
		if total, err = CheckedAdd(total, ns); err != nil {
			t.Fatal(err)
		}
	}
	if want := int64(n) * 10_000_000; total != want {
		t.Fatalf("total=%d want %d", total, want)
	}
}

func TestMulDivOverflowAndZero(t *testing.T) {
	if _, err := MulDiv(math.MaxInt64, 2, 1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("want overflow, got %v", err)
	}
	if _, err := MulDiv(1, 1, 0); err == nil {
		t.Fatal("want division by zero")
	}
	if got, err := MulDiv(-7, 1, 2); err != nil || got != -3 {
		t.Fatalf("MulDiv(-7,1,2)=%d,%v want -3", got, err)
	}
}

func TestCheckedAddSub(t *testing.T) {
	if _, err := CheckedAdd(math.MaxInt64, 1); !errors.Is(err, ErrOverflow) {
		t.Fatal("want add overflow")
	}
	if _, err := CheckedSub(math.MinInt64, 1); !errors.Is(err, ErrOverflow) {
		t.Fatal("want sub overflow")
	}
	if got, err := CheckedAdd(5, -7); err != nil || got != -2 {
		t.Fatalf("got %d,%v", got, err)
	}
}

func TestMediaTimeFormatting(t *testing.T) {
	if got := (MediaTime{Ns: 1_500_000_000}).String(); got != "1.500000000s" {
		t.Fatalf("got %s", got)
	}
	if got := (MediaTime{Ns: -1_000_000}).String(); got != "-0.001000000s" {
		t.Fatalf("got %s", got)
	}
	if got := (MediaTime{Ns: NsPerSecond + 1}).String(); got != "1.000000001s" {
		t.Fatalf("got %s", got)
	}
	if got := (MediaTime{Ns: 3}).Add(4).Sub(MediaTime{Ns: 2}); got != 5 {
		t.Fatalf("got %d", got)
	}
}
