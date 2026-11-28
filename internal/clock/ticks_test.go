package clock

import (
	"errors"
	"math"
	"testing"
)

func TestFromRationalExactAndRounding(t *testing.T) {
	tests := []struct {
		num, den int64
		want     Ticks
		wantErr  error
	}{
		{1, 1, 90000, nil},
		{1, 1000, 90, nil},
		{1, 2, 45000, nil},
		{1, 90000, 1, nil},
		{1, 180000, 0, ErrInexact},
		{3, 90000, 3, nil},
		{0, 1, 0, nil},
		{-1, 1, 0, ErrInvalidConversion},
		{1, 0, 0, ErrInvalidConversion},
		{1, -1, 0, ErrInvalidConversion},
		{math.MaxInt64, 1, 0, ErrOverflow},
	}
	for _, tc := range tests {
		got, err := FromRationalExact(tc.num, tc.den)
		if !errors.Is(err, tc.wantErr) {
			t.Fatalf("FromRationalExact(%d,%d) err=%v want %v", tc.num, tc.den, err, tc.wantErr)
		}
		if err == nil && got != tc.want {
			t.Fatalf("FromRationalExact(%d,%d)=%d want %d", tc.num, tc.den, got, tc.want)
		}
	}
	// Non-exact conversion rounds halves up.
	got, err := FromRational(1, 180000)
	if err != nil || got != 1 {
		t.Fatalf("FromRational(1,180000)=%d,%v want 1", got, err)
	}
}

func TestFromNanos(t *testing.T) {
	if v, err := FromNanos(1_000_000_000); err != nil || v != 90000 {
		t.Fatalf("1s=%d,%v", v, err)
	}
	if v, err := FromNanos(1); err != nil || v != 0 {
		t.Fatalf("1ns=%d,%v", v, err)
	}
	if _, err := FromNanos(-1); err == nil {
		t.Fatal("negative nanos accepted")
	}
}

func TestFromRationalOverflow(t *testing.T) {
	if _, err := FromRational(1<<62, 1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("want overflow, got %v", err)
	}
	if _, err := FromSamples(1, 0); !errors.Is(err, ErrInvalidConversion) {
		t.Fatalf("want invalid conversion, got %v", err)
	}
}

func TestParseTimecode(t *testing.T) {
	cases := []struct {
		in   string
		want Ticks
	}{
		{"00:00:01.000", 90000},
		{"00:00:00.500", 45000},
		{"1:02:03.004", 335070360},
		{"00:01.5", 135000},
		{"2.25", 202500},
		{"00:00:00,250", 22500},
		{"00:00:00.000000001", 0}, // rounds down at sub-tick resolution
	}
	for _, tc := range cases {
		got, err := ParseTimecode(tc.in)
		if err != nil {
			t.Fatalf("ParseTimecode(%q) error %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("ParseTimecode(%q)=%d want %d", tc.in, got, tc.want)
		}
	}
	bad := []string{"", "abc", "00:61:00.000", "1:2:3:4", "00:00:00.", "00:00:00.1234567890", "-1"}
	for _, in := range bad {
		if _, err := ParseTimecode(in); err == nil {
			t.Fatalf("ParseTimecode(%q) should fail", in)
		}
	}
}

func TestParseTimecodeOverflow(t *testing.T) {
	if _, err := ParseTimecode("999999999999999999999:00:00"); !errors.Is(err, ErrOverflow) {
		t.Fatalf("want overflow, got %v", err)
	}
}

func TestAddChecked(t *testing.T) {
	if v, err := AddChecked(1, 2); err != nil || v != 3 {
		t.Fatalf("AddChecked(1,2)=%d,%v", v, err)
	}
	if _, err := AddChecked(Ticks(math.MaxInt64), 1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("want overflow, got %v", err)
	}
	if _, err := AddChecked(-1, 1); !errors.Is(err, ErrInvalidConversion) {
		t.Fatalf("want invalid, got %v", err)
	}
}

func TestCursorRegression(t *testing.T) {
	var c Cursor
	if err := c.Advance(10); err != nil {
		t.Fatal(err)
	}
	if err := c.Advance(10); err != nil {
		t.Fatalf("equal tick should be allowed: %v", err)
	}
	err := c.Advance(9)
	if !errors.Is(err, ErrRegression) {
		t.Fatalf("want regression, got %v", err)
	}
	c.Reset()
	if err := c.Advance(1); err != nil {
		t.Fatalf("after reset: %v", err)
	}
}

func TestRange(t *testing.T) {
	if !(Range{Start: 0, End: 1}).Valid() {
		t.Fatal("valid range rejected")
	}
	if (Range{Start: 2, End: 1}).Valid() {
		t.Fatal("inverted range accepted")
	}
	if (Range{Start: -1, End: 1}).Valid() {
		t.Fatal("negative range accepted")
	}
	if d := (Range{Start: 5, End: 10}).Duration(); d != 5 {
		t.Fatalf("duration %d", d)
	}
}
