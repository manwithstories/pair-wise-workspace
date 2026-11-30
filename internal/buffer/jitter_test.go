package buffer

import (
	"testing"

	"archiver/internal/rtp"
)

func pkt(ext uint64, arrival int64) *rtp.Packet {
	return &rtp.Packet{ExtSeq: ext, ArrivalNs: arrival}
}

func TestLatePacketNotRecommitted(t *testing.T) {
	b := New(16, 1_000_000, 5_000_000, 100_000_000)
	b.Push(pkt(1, 0))
	b.Push(pkt(2, 1_000_000))
	// commit packets 1 and 2
	if got := b.Due(200_000_000); len(got) != 2 {
		t.Fatalf("due=%d, want 2", len(got))
	}
	// a straggler for an already-committed position must be rejected
	if b.Push(pkt(1, 300_000_000)) {
		t.Fatal("late packet accepted")
	}
	if len(b.Drops) != 1 || b.Drops[0].Reason != DropLate {
		t.Fatalf("drops=%+v", b.Drops)
	}
	if got := b.Flush(); len(got) != 0 {
		t.Fatalf("late packet leaked into output: %d", len(got))
	}
}

func TestCapacityDropRecordsReason(t *testing.T) {
	b := New(4, 1_000_000, 5_000_000, 100_000_000)
	for i := uint64(0); i < 6; i++ {
		b.Push(pkt(i, int64(i)*1_000_000))
	}
	if b.Len() > 4 {
		t.Fatalf("len=%d exceeds capacity", b.Len())
	}
	var capDrops int
	for _, d := range b.Drops {
		if d.Reason == DropCapacity {
			capDrops++
		}
	}
	if capDrops != 2 {
		t.Fatalf("capacity drops=%d, want 2 (drops=%+v)", capDrops, b.Drops)
	}
}

func TestDuplicateInBufferDropped(t *testing.T) {
	b := New(16, 1_000_000, 5_000_000, 100_000_000)
	b.Push(pkt(5, 0))
	if b.Push(pkt(5, 1_000)) {
		t.Fatal("duplicate accepted")
	}
	if b.Drops[0].Reason != DropDuplicate {
		t.Fatalf("drops=%+v", b.Drops)
	}
}

func TestAdaptiveDelayTracksJitter(t *testing.T) {
	b := New(64, 1_000_000, 2_000_000, 50_000_000)
	// alternating early/late arrivals create ~10ms jitter
	for i := uint64(0); i < 40; i++ {
		arr := int64(i) * 1_000_000
		if i%2 == 0 {
			arr += 10_000_000
		}
		b.Push(pkt(i, arr))
	}
	if b.Jitter() <= 0 {
		t.Fatalf("jitter estimate did not move: %d", b.Jitter())
	}
	if b.TargetDelay() < 2_000_000 || b.TargetDelay() > 50_000_000 {
		t.Fatalf("target delay out of bounds: %d", b.TargetDelay())
	}
	if b.TargetDelay() == 2_000_000 {
		t.Fatalf("target delay never adapted (jitter=%d)", b.Jitter())
	}
}

func TestDueReleasesInSequenceOrder(t *testing.T) {
	b := New(16, 1_000_000, 1_000_000, 10_000_000)
	// push out of order
	b.Push(pkt(3, 0))
	b.Push(pkt(1, 0))
	b.Push(pkt(2, 0))
	out := b.Due(1 << 60)
	if len(out) != 3 {
		t.Fatalf("due=%d, want 3", len(out))
	}
	for i, p := range out {
		if p.ExtSeq != uint64(i+1) {
			t.Fatalf("out[%d].ExtSeq=%d", i, p.ExtSeq)
		}
	}
}

func TestFlushEmptiesBuffer(t *testing.T) {
	b := New(16, 1_000_000, 1_000_000, 10_000_000)
	b.Push(pkt(9, 0))
	b.Push(pkt(7, 0))
	out := b.Flush()
	if len(out) != 2 || out[0].ExtSeq != 7 || out[1].ExtSeq != 9 {
		t.Fatalf("flush=%+v", out)
	}
	if b.Len() != 0 {
		t.Fatalf("buffer not empty after flush")
	}
}
