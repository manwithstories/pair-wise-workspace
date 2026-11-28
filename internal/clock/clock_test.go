package clock

import (
	"testing"

	"relay/internal/fault"
)

func TestScaleIsExactAndMonotonic(t *testing.T) {
	r := Rate(44100)
	var prev int64
	for n := int64(0); n <= 100000; n += 7 {
		got := r.Scale(n)
		if got < prev {
			t.Fatalf("scale regressed at %d", n)
		}
		want := n * 48000 / 44100
		if got != want {
			t.Fatalf("scale(%d)=%d want %d", n, got, want)
		}
		prev = got
	}
	if r.Scale(0) != 0 || r.Scale(-5) != 0 {
		t.Fatal("non-positive frame counts must map to zero")
	}
}

func TestMapRangeIsAdditive(t *testing.T) {
	r := Rate(44100)
	// Splitting a range must not change the total mapped span.
	start, total := int64(1234), int64(4410)
	a, ac := r.MapRange(start, total/2)
	b, bc := r.MapRange(start+total/2, total-total/2)
	if a+ac != b {
		t.Fatalf("adjacent ranges do not meet: %d+%d != %d", a, ac, b)
	}
	_, whole := r.MapRange(start, total)
	if ac+bc != whole {
		t.Fatalf("split count %d != whole %d", ac+bc, whole)
	}
}

func TestAnchorSpacing(t *testing.T) {
	if !NewTimestamp(0).Anchor() || !NewTimestamp(KeyframeEvery).Anchor() {
		t.Fatal("multiples of the interval must be anchors")
	}
	if NewTimestamp(KeyframeEvery - 1).Anchor() {
		t.Fatal("non-multiples are not anchors")
	}
	if Nanos(KeyframeEvery) != 100_000_000 {
		t.Fatalf("100 ms is %d ns", Nanos(KeyframeEvery))
	}
	if FramesFromNanos(Nanos(KeyframeEvery)) != KeyframeEvery {
		t.Fatal("nanos round trip failed")
	}
}

func TestMonotonicRejectsRegression(t *testing.T) {
	var m Monotonic
	if err := m.Observe(NewTimestamp(4800)); err != nil {
		t.Fatal(err)
	}
	if err := m.Observe(NewTimestamp(4800)); err != nil {
		t.Fatalf("equal timestamp must be allowed: %v", err)
	}
	err := m.Observe(NewTimestamp(4799))
	if err == nil || fault.CodeOf(err) != string(fault.CodeClockRegression) || fault.ExitCode(err) != 3 {
		t.Fatalf("want clock regression, got %v", err)
	}
	if err := m.Observe(NewTimestamp(-1)); err == nil {
		t.Fatal("negative frame must be rejected")
	}
}

func TestRateValidity(t *testing.T) {
	for _, r := range []Rate{0, -1, 900000} {
		if r.Valid() {
			t.Fatalf("rate %d should be invalid", r)
		}
	}
	for _, r := range []Rate{8000, 44100, 48000, 96000} {
		if !r.Valid() {
			t.Fatalf("rate %d should be valid", r)
		}
	}
}
