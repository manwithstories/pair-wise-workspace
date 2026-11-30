package rtpf

import (
	"fmt"
	"testing"

	"archivectl/internal/model"
)

func mkRec(recv uint64, seq uint16) *Record {
	return &Record{RecvSeq: recv, Packet: &Packet{Kind: KindRTP, Seq: seq}}
}

func seqs(recs []*Record) []uint16 {
	out := make([]uint16, len(recs))
	for i, r := range recs {
		out[i] = r.Packet.Seq
	}
	return out
}

func TestReorderInOrder(t *testing.T) {
	fl := model.NewFaultLog()
	r := NewReorderer(4, fl)
	var out []*Record
	for i := 0; i < 6; i++ {
		out = append(out, r.Push(mkRec(uint64(i+1), uint16(10+i)))...)
	}
	out = append(out, r.Flush()...)
	if got := fmt.Sprint(seqs(out)); got != "[10 11 12 13 14 15]" {
		t.Fatalf("got %s", got)
	}
}

func TestReorderOutOfOrder(t *testing.T) {
	fl := model.NewFaultLog()
	r := NewReorderer(4, fl)
	var out []*Record
	for _, s := range []uint16{10, 12, 11, 13} {
		out = append(out, r.Push(mkRec(uint64(s), s))...)
	}
	out = append(out, r.Flush()...)
	if got := fmt.Sprint(seqs(out)); got != "[10 11 12 13]" {
		t.Fatalf("got %s", got)
	}
	if fl.Count(model.ClassDuplicatePacket) != 0 || fl.Count(model.ClassDroppedPacket) != 0 {
		t.Fatalf("unexpected faults: %+v", fl.Snapshot())
	}
}

func TestReorderDuplicate(t *testing.T) {
	fl := model.NewFaultLog()
	r := NewReorderer(8, fl)
	var out []*Record
	for _, s := range []uint16{1, 2, 2, 3} {
		out = append(out, r.Push(mkRec(uint64(s), s))...)
	}
	if fl.Count(model.ClassDuplicatePacket) != 1 {
		t.Fatalf("duplicates = %d", fl.Count(model.ClassDuplicatePacket))
	}
	if got := fmt.Sprint(seqs(out)); got != "[1 2 3]" {
		t.Fatalf("got %s", got)
	}
}

func TestReorderGapBeyondWindow(t *testing.T) {
	fl := model.NewFaultLog()
	r := NewReorderer(4, fl)
	var out []*Record
	// seq 2 missing; push 1 then 3..12 so the window is exceeded.
	for s := uint16(1); s <= 12; s++ {
		if s == 2 {
			continue
		}
		out = append(out, r.Push(mkRec(uint64(s), s))...)
	}
	out = append(out, r.Flush()...)
	got := seqs(out)
	if got[0] != 1 || len(got) != 11 {
		t.Fatalf("got %v", got)
	}
	if fl.Count(model.ClassDroppedPacket) != 1 {
		t.Fatalf("dropped = %d", fl.Count(model.ClassDroppedPacket))
	}
	snap := fl.Snapshot()
	sample := snap.Samples[string(model.ClassDroppedPacket)][0]
	if sample.RecvSeq == nil || *sample.RecvSeq != 7 {
		t.Fatalf("dropped sample recv = %v", sample.RecvSeq)
	}
}

func TestReorderLate(t *testing.T) {
	fl := model.NewFaultLog()
	r := NewReorderer(2, fl)
	r.Push(mkRec(1, 1))
	r.Push(mkRec(2, 2))
	r.Push(mkRec(3, 4)) // gap on 3
	r.Push(mkRec(4, 5))
	r.Push(mkRec(5, 6)) // window exceeded: 3 is declared missing
	r.Push(mkRec(6, 3)) // arrives too late
	if fl.Count(model.ClassLatePacket) != 1 {
		t.Fatalf("late = %d", fl.Count(model.ClassLatePacket))
	}
}

func TestReorderWraparound(t *testing.T) {
	fl := model.NewFaultLog()
	r := NewReorderer(8, fl)
	var out []*Record
	for _, s := range []uint16{65534, 65535, 0, 1} {
		out = append(out, r.Push(mkRec(uint64(s), s))...)
	}
	out = append(out, r.Flush()...)
	want := []uint16{65534, 65535, 0, 1}
	if got := seqs(out); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v", got)
	}
}
