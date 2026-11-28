package mediatime

import "testing"

func TestRescaleExact(t *testing.T) {
	// 1 second of 48 kHz samples must be exactly 90000 ticks at 90 kHz.
	got := FromSamples(48000, 48000).Rescale(Base90k)
	if got.Value != 90000 {
		t.Fatalf("got %d, want 90000", got.Value)
	}
}

func TestRescaleRoundingWithinHalfSample(t *testing.T) {
	// Any microsecond timestamp must round-trip through 48 kHz samples
	// with an error of at most half a sample.
	for us := int64(0); us < 100000; us += 999 {
		s := Micro(us).Samples(48000)
		back := FromSamples(s, 48000).Microseconds()
		diff := back - us
		if diff < 0 {
			diff = -diff
		}
		if diff > 11 { // half a sample at 48 kHz is ~10.4 us
			t.Fatalf("us=%d round trip diff %d us", us, diff)
		}
	}
}

func TestCompareAcrossBases(t *testing.T) {
	a := FromSamples(48000, 48000)
	b := T(90000, Base90k)
	if Compare(a, b) != 0 {
		t.Fatal("1s of samples must equal 90000 ticks of 90 kHz")
	}
	if Compare(Micro(1), Micro(2)) >= 0 {
		t.Fatal("1us must be < 2us")
	}
}

func TestAddSub(t *testing.T) {
	sum := Micro(1000000).Add(FromSamples(480, 48000)) // 1s + 10ms
	if got := sum.Microseconds(); got != 1010000 {
		t.Fatalf("got %d us, want 1010000", got)
	}
	if got := sum.Sub(Micro(1000000)).Samples(48000); got != 480 {
		t.Fatalf("got %d samples, want 480", got)
	}
}

func TestRationalNormalization(t *testing.T) {
	if r := R(2, 96000); r.Num != 1 || r.Den != 48000 {
		t.Fatalf("got %v", r)
	}
	if r := R(3, -9); r.Num != -1 || r.Den != 3 {
		t.Fatalf("got %v", r)
	}
}

func TestNegativeTimestamps(t *testing.T) {
	if got := Micro(-1).Samples(48000); got != 0 {
		t.Fatalf("got %d, want 0 (round half away from zero)", got)
	}
	if got := Micro(-11).Samples(48000); got != -1 && got != 0 {
		t.Fatalf("got %d", got)
	}
}
