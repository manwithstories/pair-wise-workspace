package media

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestTimebaseExactConversions(t *testing.T) {
	cases := []struct {
		tps   int64
		ticks int64
		want  int64
	}{
		{1, 3, 3 * NanosPerSecond},
		{1000, 1, 1_000_000},
		{24000, 10, 416_666}, // floor(10*1e9/24000)
		{24, 1, 41_666_666},  // floor(1e9/24)
		{24, 24, NanosPerSecond},
		{NanosPerSecond, 999_999_999, 999_999_999},
	}
	for _, c := range cases {
		tb, err := NewTimebase(c.tps)
		if err != nil {
			t.Fatalf("NewTimebase(%d): %v", c.tps, err)
		}
		got, err := tb.TicksToNs(c.ticks)
		if err != nil {
			t.Fatalf("TicksToNs(%d @ %d): %v", c.ticks, c.tps, err)
		}
		if got != c.want {
			t.Errorf("TicksToNs(%d @ %d)=%d want %d", c.ticks, c.tps, got, c.want)
		}
		back, err := tb.NsToTicks(c.want)
		if err != nil {
			t.Fatalf("NsToTicks: %v", err)
		}
		if back > c.ticks {
			t.Errorf("NsToTicks rounded up: ticks %d -> %dns -> %d", c.ticks, c.want, back)
		}
	}
}

func TestTimebaseRejectsInvalidRates(t *testing.T) {
	for _, tps := range []int64{0, -1, NanosPerSecond + 1} {
		_, err := NewTimebase(tps)
		f, ok := AsFault(err)
		if !ok || f.Code != FaultTimebaseInvalid || !strings.Contains(err.Error(), "recoverable=false") {
			t.Fatalf("tps=%d err=%v", tps, err)
		}
	}
}

func TestTimebaseOverflowAndRegression(t *testing.T) {
	tb, _ := NewTimebase(1)
	if _, err := tb.TicksToNs(math.MaxInt64/2 + 1); err == nil {
		t.Fatal("expected overflow")
	} else if f, _ := AsFault(err); f.Code != FaultTimebaseOverflow {
		t.Fatalf("code=%s", f.Code)
	}
	if _, err := tb.TicksToNs(-1); err == nil {
		t.Fatal("expected regression")
	} else if f, _ := AsFault(err); f.Code != FaultTimeRegression {
		t.Fatalf("code=%s", f.Code)
	}
	f, ok := AsFault(CheckTimestamp("v1", 4, 100, 90))
	if !ok || f.Code != FaultTimeRegression || f.Track != "v1" || !f.HasFrame || f.Frame != 4 {
		t.Fatalf("regression fault=%+v", f)
	}
	if f.Span != (TimeSpan{StartNs: 100, EndNs: 90, Set: true}) {
		t.Fatalf("span=%+v", f.Span)
	}
}

func TestCheckTimestampDuplicate(t *testing.T) {
	err := CheckTimestamp("a", 2, 50, 50)
	f, ok := AsFault(err)
	if !ok || f.Code != FaultDuplicateTimestamp {
		t.Fatalf("err=%v", err)
	}
	if CheckTimestamp("a", 2, 50, 51) != nil {
		t.Fatal("forward time must be accepted")
	}
}

type wrapped struct{ err error }

func (w wrapped) Error() string { return "wrap: " + w.err.Error() }
func (w wrapped) Unwrap() error { return w.err }

func TestFaultContextAcrossWrapping(t *testing.T) {
	base := NewFault(FaultHashMismatch, StageAdapter, "bad digest").
		WithTrack("v1").WithFrame(7).WithSpan(10, 20).WithRecoverable(true).WithSource("v1/0007.png")
	err := wrapped{base}
	if _, ok := AsFault(err); !ok {
		t.Fatal("AsFault failed through wrapper")
	}
	if !IsRecoverable(err) {
		t.Fatal("IsRecoverable should see through wrapper")
	}
	msg := err.Error()
	for _, want := range []string{"adapter/hash_mismatch", "track=v1", "frame=7", "[10ns,20ns]", "recoverable=true", "source=v1/0007.png"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q missing %q", msg, want)
		}
	}
	var got *Fault
	if !errors.As(err, &got) || got != base {
		t.Fatal("errors.As should return the original fault")
	}
	plain := errors.New("plain")
	if IsRecoverable(plain) {
		t.Fatal("plain errors are unrecoverable")
	}
}
