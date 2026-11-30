package media

import (
	"testing"
	"time"
)

func TestAudioSpecTicks(t *testing.T) {
	a := DefaultAudioSpec()
	if a.Samples(20 * time.Millisecond) != 960 {
		t.Fatalf("samples = %d", a.Samples(20*time.Millisecond))
	}
	if a.Ticks(1_000_000) != 48000 {
		t.Fatalf("ticks = %d", a.Ticks(1_000_000))
	}
}

func TestSegmentDuration(t *testing.T) {
	s := Segment{FromUS: 1_000_000, ToUS: 6_000_000}
	if s.Duration() != 5*time.Second {
		t.Fatalf("duration = %v", s.Duration())
	}
	if s.String() == "" {
		t.Fatal("empty string")
	}
}
