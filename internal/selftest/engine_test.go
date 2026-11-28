package selftest

import (
	"testing"

	"github.com/clearliu/archivectl/clock"
	"github.com/clearliu/archivectl/transport"
)

// TestTransportSegmentRoundTrip drives the sender/receiver cycle over
// synthetic bytes (no FFmpeg) and proves a recoverable plan restores every
// byte while an over-limit plan anchors a failure.
func TestTransportSegmentRoundTrip(t *testing.T) {
	eng := newEngine(19)
	raw := make([]byte, 7777)
	for i := range raw {
		raw[i] = byte(i*13 + 5)
	}

	// Recoverable plan: full byte-level round trip, some packets rebuilt.
	rec, nRec, failSeq, err := eng.transportSegment(12345, raw, transport.DefaultRecoverablePlan())
	if err != nil {
		t.Fatalf("recoverable plan failed: %v", err)
	}
	if failSeq != -1 {
		t.Fatalf("unexpected failure seq %d", failSeq)
	}
	if !bytesEqual(rec, raw) {
		t.Fatal("recoverable plan did not restore source bytes")
	}
	if nRec == 0 {
		t.Fatal("expected at least one recovered packet")
	}

	// Over-limit plan: must surface an unrecoverable fault with an anchor.
	_, _, overFail, overErr := eng.transportSegment(999, raw, transport.OverLimitPlan())
	if clock.AsFault(overErr) == nil || clock.AsFault(overErr).Class != clock.FaultUnrecoverable {
		t.Fatalf("expected unrecoverable fault, got %v", overErr)
	}
	if overFail < 0 {
		t.Fatal("over-limit failure missing sequence anchor")
	}
}

// TestLayerSeedIndependence verifies different layers get different but
// deterministic seeds.
func TestLayerSeedIndependence(t *testing.T) {
	a := layerSeed(19, 0)
	b := layerSeed(19, 1)
	if a == b {
		t.Fatal("layer seeds must differ")
	}
	if layerSeed(19, 0) != a {
		t.Fatal("layer seed not deterministic")
	}
}

// TestClockHelpers guards the segment anchoring used by the fan-in clock.
func TestClockHelpers(t *testing.T) {
	if got := clockSec(3); got != clock.Nanosecond(3*clock.NanosecondsPerSecond) {
		t.Fatalf("clockSec = %d", got)
	}
	if got := pad(7); got != "00007" {
		t.Fatalf("pad = %q", got)
	}
	if got := pad(12345); got != "12345" {
		t.Fatalf("pad wide = %q", got)
	}
}
