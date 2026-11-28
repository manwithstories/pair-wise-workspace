package timebase

import "testing"

func TestNewRejectsBadRate(t *testing.T) {
	if _, err := New(0); err == nil {
		t.Fatal("expected error for zero rate")
	}
	if _, err := New(-90000); err == nil {
		t.Fatal("expected error for negative rate")
	}
}

func TestSharedClockRoundTrip(t *testing.T) {
	c := MustNew(TicksPerSecond)
	for _, src := range []int64{0, 1, 89999, 90000, 123456789} {
		if got := c.ToShared(src); got != src {
			t.Fatalf("90kHz identity broken: %d -> %d", src, got)
		}
		if got := c.FromShared(src); got != src {
			t.Fatalf("90kHz inverse broken: %d -> %d", src, got)
		}
	}
}

func TestCrossRateConversion(t *testing.T) {
	millis := MustNew(1000) // wall-clock ms domain
	cases := []struct {
		ms, ticks int64
	}{
		{0, 0},
		{1000, 90000},
		{1, 90},
		{33, 2970},
		{10, 900},
	}
	for _, tc := range cases {
		if got := millis.ToShared(tc.ms); got != tc.ticks {
			t.Errorf("ms %d -> ticks %d, want %d", tc.ms, got, tc.ticks)
		}
		if got := millis.FromShared(tc.ticks); got != tc.ms {
			t.Errorf("ticks %d -> ms %d, want %d", tc.ticks, got, tc.ms)
		}
	}
}

func TestFortyEightkHzConversion(t *testing.T) {
	// 48 kHz audio domain: 48000 samples/s -> 90000 ticks/s (ratio 15/8).
	audio := MustNew(48000)
	if got := audio.ToShared(48000); got != 90000 {
		t.Fatalf("48k second boundary: got %d", got)
	}
	if got := audio.ToShared(8); got != 15 {
		t.Fatalf("8 audio samples should be 15 ticks, got %d", got)
	}
	if got := audio.FromShared(15); got != 8 {
		t.Fatalf("15 ticks should be 8 samples, got %d", got)
	}
}

func TestMillisHelpersAndAbs(t *testing.T) {
	if got := ToMillis(90000); got != 1000 {
		t.Fatalf("ToMillis = %d", got)
	}
	if got := FromMillis(1000); got != 90000 {
		t.Fatalf("FromMillis = %d", got)
	}
	if Abs(10, 7) != 3 || Abs(7, 10) != 3 {
		t.Fatal("Abs broken")
	}
	if Duration(90000) != 1.0 {
		t.Fatal("Duration broken")
	}
}
