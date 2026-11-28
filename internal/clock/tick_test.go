package clock

import (
	"errors"
	"math"
	"testing"
)

func TestRateValid(t *testing.T) {
	if (Rate{Num: 25, Den: 1}).Valid() != true {
		t.Fatal("25/1 must be valid")
	}
	for _, r := range []Rate{{0, 1}, {1, 0}, {0, 0}} {
		if r.Valid() {
			t.Fatalf("%v must be invalid", r)
		}
	}
}

func TestConvertMilliseconds(t *testing.T) {
	r25 := Rate{Num: 25, Den: 1}
	cases := []struct {
		ticks int64
		want  int64
	}{
		{0, 0},
		{1, 40},   // 1000/25
		{25, 1000}, // one second
		{13, 520},
	}
	for _, c := range cases {
		got, err := Millis(c.ticks, r25)
		if err != nil {
			t.Fatalf("Millis(%d): %v", c.ticks, err)
		}
		if got != c.want {
			t.Fatalf("Millis(%d)=%d want %d", c.ticks, got, c.want)
		}
	}
}

func TestConvertHalfUpRounding(t *testing.T) {
	// 3 ticks at 30fps = 100ms exactly; 1 tick at 30fps = 33.333 -> 33
	got, err := Millis(1, Rate{Num: 30, Den: 1})
	if err != nil || got != 33 {
		t.Fatalf("30fps single tick = %d, err=%v, want 33", got, err)
	}
	// HalfUp: 5/2 -> 3 (2.5 rounds up), 4/2 -> 2
	if q, ok := HalfUp(5, 2); !ok || q != 3 {
		t.Fatalf("HalfUp(5,2)=%d,%v want 3", q, ok)
	}
	if q, ok := HalfUp(4, 2); !ok || q != 2 {
		t.Fatalf("HalfUp(4,2)=%d,%v want 2", q, ok)
	}
}

func TestConvertInvalidTimebase(t *testing.T) {
	_, err := Convert(1, Rate{0, 1}, Rate{25, 1})
	ce, ok := AsError(err)
	if !ok || ce.Kind != KindTimebase || ce.Phase != PhaseClock {
		t.Fatalf("want KindTimebase clock error, got %v", err)
	}
	if Hard(ce.Kind) != true {
		t.Fatal("invalid timebase must be hard")
	}
}

func TestConvertOverflow(t *testing.T) {
	_, err := Millis(math.MaxInt64, Rate{Num: 1, Den: 1})
	ce, ok := AsError(err)
	if !ok || ce.Kind != KindOverflow {
		t.Fatalf("want overflow error, got %v", err)
	}
	if Hard(ce.Kind) != true {
		t.Fatal("overflow must be hard")
	}
}

func TestCheckOrder(t *testing.T) {
	ref := FrameRef{Node: "edge-1", Track: "main", Seq: 7}
	if err := CheckOrder(10, 11, ref); err != nil {
		t.Fatalf("strict increase accepted: %v", err)
	}
	for _, pair := range [][2]int64{{11, 11}, {12, 11}} {
		err := CheckOrder(pair[0], pair[1], ref)
		ce, ok := AsError(err)
		if !ok || ce.Kind != KindOrder || ce.Ref != ref {
			t.Fatalf("pair %v want order error with ref, got %v", pair, err)
		}
	}
}

func TestMulOverflow64(t *testing.T) {
	// 2^60 fits uint64, no overflow.
	if _, _, ov := MulOverflow64(1<<40, 1<<20); ov {
		t.Fatal("2^60 product must not overflow uint64")
	}
	lo, hi, ov := MulOverflow64(math.MaxUint64, 2)
	if !ov || hi != 1 || lo != math.MaxUint64-1 {
		t.Fatalf("maxuint*2 = hi=%d lo=%d ov=%v", hi, lo, ov)
	}
	// 2^40 * 2^30 = 2^70: high half holds 2^6.
	lo, hi, ov = MulOverflow64(1<<40, 1<<30)
	if !ov || hi != 1<<6 || lo != 0 {
		t.Fatalf("2^70 = hi=%d lo=%d ov=%v", hi, lo, ov)
	}
	if _, _, ov := MulOverflow64(100, 200); ov {
		t.Fatal("20000 must not overflow")
	}
}

func TestErrorUnwrap(t *testing.T) {
	ce := NewError(FrameRef{Node: "n", Track: "t", Seq: 1}, PhaseDecode, 42, KindCRC, "bad crc")
	wrapped := errors.Join(ce)
	got, ok := AsError(wrapped)
	if !ok || got.Offset != 42 || got.Kind != KindCRC {
		t.Fatalf("AsError failed: %+v", got)
	}
	if s := ce.Error(); s == "" {
		t.Fatal("empty error string")
	}
}
