package rtpf

import (
	"fmt"
	"testing"

	"archivectl/internal/model"
)

func TestReorderDroppedReportedAtWindowEdge(t *testing.T) {
	fl := model.NewFaultLog()
	r := NewReorderer(4, fl)
	var out []*Record
	for s := uint16(1); s <= 12; s++ {
		if s == 2 {
			continue
		}
		out = append(out, r.Push(mkRec(uint64(s), s))...)
	}
	if got := fmt.Sprint(seqs(out)); got != "[1 3 4 5 6 7 8 9 10 11 12]" {
		t.Fatalf("got %s", got)
	}
	snap := fl.Snapshot()
	samples := snap.Samples[string(model.ClassDroppedPacket)]
	if len(samples) != 1 || samples[0].RecvSeq == nil || *samples[0].RecvSeq != 7 {
		t.Fatalf("dropped fault must carry the exposing receive seq: %+v", samples)
	}
}

func TestReorderWindowClamped(t *testing.T) {
	fl := model.NewFaultLog()
	if NewReorderer(0, fl).Window() != 1 {
		t.Fatal("lower clamp failed")
	}
	if NewReorderer(1000, fl).Window() != 64 {
		t.Fatal("upper clamp failed")
	}
}
