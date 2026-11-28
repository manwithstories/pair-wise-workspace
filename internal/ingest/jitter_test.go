package ingest

import (
	"bytes"
	"io"
	"testing"

	"bcast/internal/fault"
)

func pkt(seq uint16, ssrc uint32) Packet {
	return Packet{Seq: seq, Timestamp: uint32(seq) * 3000, SSRC: ssrc, Payload: []byte{byte(seq), byte(seq >> 8)}}
}

type mapRepair map[uint16][]byte

func (m mapRepair) Lookup(seq uint16) ([]byte, bool) {
	p, ok := m[seq]
	return p, ok
}

func drain(b *Buffer) ([][]byte, error) {
	var out [][]byte
	for {
		p, err := b.Pop()
		if err != nil {
			return out, err
		}
		if p == nil {
			return out, nil
		}
		out = append(out, p)
	}
}

func TestParseTruncated(t *testing.T) {
	if _, err := Parse([]byte{0x80}); !fault.Is(err, fault.KindTruncated) {
		t.Fatalf("want truncated, got %v", err)
	}
	raw := pkt(7, 1).Marshal()
	if _, err := Parse(raw[:6]); !fault.Is(err, fault.KindTruncated) {
		t.Fatalf("want truncated, got %v", err)
	}
	if _, err := Parse(raw); err != nil {
		t.Fatalf("clean parse failed: %v", err)
	}
}

func TestDuplicateAndReorder(t *testing.T) {
	b := NewBuffer(64, 4, nil)
	seqs := []uint16{10, 11, 13, 12, 12, 14} // 12 reordered, then duplicated
	for _, s := range seqs {
		if err := b.Push(pkt(s, 1)); err != nil {
			t.Fatal(err)
		}
	}
	out, err := drain(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 5 {
		t.Fatalf("got %d payloads, want 5", len(out))
	}
	st := b.Stats()
	if st.Duplicates != 1 || st.Reordered != 1 {
		t.Fatalf("stats %+v", st)
	}
	for i, p := range out {
		if p[0] != byte(10+i) {
			t.Fatalf("out of order at %d", i)
		}
	}
}

func TestWraparound(t *testing.T) {
	b := NewBuffer(64, 4, nil)
	for _, s := range []uint16{65534, 65535, 0, 1} {
		if err := b.Push(pkt(s, 1)); err != nil {
			t.Fatal(err)
		}
	}
	out, err := drain(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 4 || b.Stats().Wraps != 1 {
		t.Fatalf("out=%d wraps=%d", len(out), b.Stats().Wraps)
	}
	if out[3][0] != 1 {
		t.Fatal("wrap order broken")
	}
}

func TestSSRCConflict(t *testing.T) {
	b := NewBuffer(64, 4, nil)
	_ = b.Push(pkt(1, 0xaaaa))
	err := b.Push(pkt(2, 0xbbbb))
	if !fault.Is(err, fault.KindSSRCConflict) {
		t.Fatalf("want ssrc conflict, got %v", err)
	}
}

func TestBoundedWindowCountsLate(t *testing.T) {
	b := NewBuffer(4, 3, nil)
	_ = b.Push(pkt(100, 1))
	if err := b.Push(pkt(104, 1)); err != nil { // 104-100 >= window
		t.Fatal(err)
	}
	if b.Stats().Late != 1 {
		t.Fatalf("stats %+v", b.Stats())
	}
}

func TestRepairAndUnrecoverable(t *testing.T) {
	// Gap of one at seq 12, repair record holds it.
	rep := mapRepair{12: {0xaa, 0xbb}}
	b := NewBuffer(64, 2, rep)
	for _, s := range []uint16{10, 11, 13, 14} {
		_ = b.Push(pkt(s, 1))
	}
	out, err := drain(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 5 || b.Stats().Repaired != 1 {
		t.Fatalf("out=%d stats=%+v", len(out), b.Stats())
	}
	if !bytes.Equal(out[2], []byte{0xaa, 0xbb}) {
		t.Fatal("repaired payload not in position")
	}

	// No repair record: same gap must block with a loss fault.
	b2 := NewBuffer(64, 2, nil)
	for _, s := range []uint16{10, 11, 13, 14} {
		_ = b2.Push(pkt(s, 1))
	}
	_, err = drain(b2)
	if !fault.Is(err, fault.KindLoss) {
		t.Fatalf("want loss, got %v", err)
	}
	if b2.Checkpoint() != 13 {
		t.Fatalf("checkpoint=%d, want 13", b2.Checkpoint())
	}
}

func TestTraceRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w, err := NewTraceWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	in := []Packet{pkt(1, 9), pkt(2, 9), pkt(3, 9)}
	for i := range in {
		in[i].ArrivalUs = int64(i) * 40000
		if err := w.Write(in[i]); err != nil {
			t.Fatal(err)
		}
	}
	r, err := NewTraceReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range in {
		got, err := r.Read()
		if err != nil {
			t.Fatal(err)
		}
		if got.Seq != want.Seq || got.SSRC != 9 || got.ArrivalUs != want.ArrivalUs {
			t.Fatalf("record %d mismatch: %+v", i, got)
		}
	}
	if _, err := r.Read(); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestTraceRejectsGarbage(t *testing.T) {
	if _, err := NewTraceReader(bytes.NewReader([]byte("XXXX"))); !fault.Is(err, fault.KindCorrupt) {
		t.Fatalf("want corrupt, got %v", err)
	}
}
