package fault

import (
	"strings"
	"testing"
)

func TestErrorProvenance(t *testing.T) {
	e := New(KindCorruptPacket, PhaseProbe, "bad crc").
		WithStream(1).WithOffset(40676).WithPts(52096, 1, 48000).WithPacket(130)
	if e.Kind != KindCorruptPacket || e.Phase != PhaseProbe {
		t.Fatal("kind/phase mismatch")
	}
	if e.ByteOffset != 40676 || e.StreamIndex != 1 || e.PacketIndex != 130 {
		t.Fatalf("provenance fields lost: %+v", e)
	}
	if e.LastGoodPts != 52096 || e.TimebaseDen != 48000 {
		t.Fatalf("timestamp fields lost: %+v", e)
	}
	s := e.Error()
	for _, want := range []string{"corrupt_packet", "probe", "40676", "130"} {
		if !strings.Contains(s, want) {
			t.Fatalf("error string %q missing %q", s, want)
		}
	}
}

func TestAllKindsDistinct(t *testing.T) {
	kinds := map[Kind]bool{
		KindTruncatedPacket: true, KindCorruptPacket: true,
		KindIndexGap: true, KindIllegalTimestamp: true,
	}
	if len(kinds) != 4 {
		t.Fatal("the four damage kinds must be distinct")
	}
}
