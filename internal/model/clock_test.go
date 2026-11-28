package model

import (
	"errors"
	"testing"
)

func TestRatBasic(t *testing.T) {
	a := MustRat(1, 3)
	b := MustRat(1, 6)
	s, err := a.Add(b)
	if err != nil || s.Cmp(MustRat(1, 2)) != 0 {
		t.Fatalf("1/3+1/6 = %v, %v", s, err)
	}
	d, err := a.Sub(b)
	if err != nil || d.Cmp(MustRat(1, 6)) != 0 {
		t.Fatalf("1/3-1/6 = %v, %v", d, err)
	}
	m, err := a.Mul(b)
	if err != nil || m.Cmp(MustRat(1, 18)) != 0 {
		t.Fatalf("1/3*1/6 = %v, %v", m, err)
	}
	// Non-zero origin arithmetic is preserved, never zeroed.
	base := MustRat(90000, 1)
	step := MustRat(3003, 1)
	got, _ := base.Add(step)
	if got.Cmp(MustRat(93003, 1)) != 0 {
		t.Fatalf("nonzero origin got %v", got)
	}
	if MustRat(-7, 2).Floor() != -4 {
		t.Fatal("floor of negative fraction wrong")
	}
}

func TestRatOverflow(t *testing.T) {
	big := MustRat(1<<62, 1)
	if _, err := big.Mul(MustRat(8, 1)); !errors.Is(err, errOverflow) {
		t.Fatalf("want overflow, got %v", err)
	}
	if _, err := NewRat(1, 0); !errors.Is(err, errZeroDen) {
		t.Fatal("zero denominator not rejected")
	}
	// Regression: ordinary products inside int64 must not be flagged.
	cases := [][2]int64{{90000, 1000}, {1 << 40, 16}, {-90000, 1000}, {1 << 62, 4},
		{-(1 << 62), 4}, {123456789, 987654321}}
	for _, c := range cases {
		got, ok := mul64(c[0], c[1])
		want := c[0] * c[1]
		over := want/c[1] != c[0]
		if over && ok {
			t.Fatalf("%d*%d overflow not detected", c[0], c[1])
		}
		if !over && (!ok || got != want) {
			t.Fatalf("%d*%d = %d,%v want %d", c[0], c[1], got, ok, want)
		}
	}
}

func TestRatParseRoundTrip(t *testing.T) {
	for _, s := range []string{"0", "42", "-5/7", "90000/1001"} {
		r, err := ParseRat(s)
		if err != nil || r.String() == "" {
			t.Fatalf("parse %s: %v", s, err)
		}
		b, err := r.MarshalText()
		if err != nil || string(b) != r.String() {
			t.Fatalf("round trip %s", s)
		}
	}
}

func TestFaultIs(t *testing.T) {
	err := Wrap(CodeChecksum, "frame 7", nil)
	if !errors.Is(err, ErrChecksum) {
		t.Fatal("errors.Is code match failed")
	}
	err2 := WithField(Wrap(CodeBoundary, "edge", err), "track", "v0")
	if !errors.Is(err2, ErrBoundary) || !errors.Is(err2, ErrChecksum) {
		t.Fatal("wrapped fault matching failed")
	}
}
