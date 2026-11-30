package rtp

import (
	"testing"

	"github.com/pion/rtp"
)

func mkPacket(t *testing.T, seq uint16, ts uint32) []byte {
	t.Helper()
	p := &rtp.Packet{
		Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: ts, SSRC: 7},
		Payload: []byte{0x01, 0x02},
	}
	raw, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestUnmarshalMalformed(t *testing.T) {
	p := Unmarshal([]byte{0xFF, 0x00}, 100)
	if p.Class != ErrMalformed || p.Reason == "" {
		t.Fatalf("malformed packet not classified: %+v", p)
	}
}

func TestSequencerWrap(t *testing.T) {
	var s Sequencer
	first := s.Extend(65530)
	if first != 65530 {
		t.Fatalf("first=%d", first)
	}
	wrapped := s.Extend(3) // forward wrap past 65535
	if wrapped != 65536+3 {
		t.Fatalf("wrapped=%d, want %d", wrapped, 65536+3)
	}
	late := s.Extend(65532) // straggler from previous cycle
	if late != 65532 {
		t.Fatalf("late=%d, want 65532", late)
	}
}

func TestDeduper(t *testing.T) {
	d := NewDeduper(64)
	for i := uint64(0); i < 10; i++ {
		if !d.Accept(i) {
			t.Fatalf("seq %d rejected", i)
		}
	}
	for _, dup := range []uint64{3, 3, 7} {
		if d.Accept(dup) {
			t.Fatalf("duplicate %d accepted", dup)
		}
	}
	if d.Duplicates != 3 {
		t.Fatalf("duplicates=%d, want 3", d.Duplicates)
	}
	// Far-future packet shifts the window; old seqs now count as duplicates.
	if !d.Accept(1000) {
		t.Fatal("window shift rejected new packet")
	}
	if d.Accept(0) {
		t.Fatal("stale packet accepted after window shift")
	}
}

func TestFindGapsAndRecover(t *testing.T) {
	// received: 0..9, 15..19, 100..110 — gaps 10-14 (len 5) and 20-99 (len 80)
	var recv []uint64
	for i := uint64(0); i < 10; i++ {
		recv = append(recv, i)
	}
	for i := uint64(15); i < 20; i++ {
		recv = append(recv, i)
	}
	for i := uint64(100); i <= 110; i++ {
		recv = append(recv, i)
	}
	gaps := FindGaps(recv)
	if len(gaps) != 2 || gaps[0] != (Gap{10, 14}) || gaps[1] != (Gap{20, 99}) {
		t.Fatalf("gaps=%v", gaps)
	}
	rep := NewRecoverer().Recover(recv)
	if rep.Recovered != 5 {
		t.Fatalf("recovered=%d, want 5", rep.Recovered)
	}
	if rep.Unrecoverable != 80 {
		t.Fatalf("unrecoverable=%d, want 80", rep.Unrecoverable)
	}
	if len(rep.Gaps) != 1 || rep.Gaps[0] != (Gap{20, 99}) {
		t.Fatalf("unrecoverable gaps=%v", rep.Gaps)
	}
}

func TestRecoverWindowExpiry(t *testing.T) {
	r := &Recoverer{MaxRetransmit: 8, Window: 4}
	// gaps 6-8 and 10-12, both fit retransmit; newest is 13, so only
	// the gap ending at 12 is still inside the recovery window
	recv := []uint64{5, 9, 13}
	rep := r.Recover(recv)
	if rep.Recovered != 3 || rep.Unrecoverable != 3 {
		t.Fatalf("window expiry: %+v", rep)
	}
}

func TestReorderCountsOutOfOrder(t *testing.T) {
	var pkts []*Packet
	var s Sequencer
	// arrival order: 0,1,2, 5,3,4, 6 — packets 3 and 4 arrived late
	for _, seq := range []uint16{0, 1, 2, 5, 3, 4, 6} {
		p := Unmarshal(mkPacket(t, seq, uint32(seq)*3000), int64(seq))
		p.ExtSeq = s.Extend(seq)
		pkts = append(pkts, p)
	}
	sorted, reordered := Reorder(pkts)
	if reordered != 2 {
		t.Fatalf("reordered=%d, want 2", reordered)
	}
	for i, p := range sorted {
		if p.ExtSeq != uint64(i) {
			t.Fatalf("sorted[%d]=%d", i, p.ExtSeq)
		}
	}
}

func TestBurstLossAcrossBoundary(t *testing.T) {
	// burst of 12 lost packets exceeds MaxRetransmit → unrecoverable
	var recv []uint64
	for i := uint64(0); i < 50; i++ {
		if i >= 20 && i < 32 {
			continue
		}
		recv = append(recv, i)
	}
	rep := NewRecoverer().Recover(recv)
	if rep.Unrecoverable != 12 || rep.Recovered != 0 {
		t.Fatalf("burst: %+v", rep)
	}
}

func TestStreamRecoverer(t *testing.T) {
	// Arrival order: reordering (5,3,4) must not count as loss; the
	// isolated loss of 8 is recoverable; the burst 20-31 is not.
	sr := NewStreamRecoverer()
	arrival := []uint64{0, 1, 2, 5, 3, 4, 6, 7, 9}
	for i := uint64(10); i < 60; i++ {
		if i >= 20 && i < 32 {
			continue
		}
		arrival = append(arrival, i)
	}
	for _, s := range arrival {
		sr.Observe(s)
	}
	sr.Close()
	if sr.Recovered != 1 {
		t.Fatalf("recovered=%d, want 1 (only seq 8)", sr.Recovered)
	}
	if sr.Unrecoverable != 12 {
		t.Fatalf("unrecoverable=%d, want 12 (burst 20-31)", sr.Unrecoverable)
	}
}

func TestStreamRecovererWindow(t *testing.T) {
	// A gap still open when the window slides past is finalised by age,
	// not only at Close.
	sr := &StreamRecoverer{Rec: Recoverer{MaxRetransmit: 8, Window: 4}}
	for _, s := range []uint64{0, 2, 3, 4, 5, 6, 7, 8} { // seq 1 missing
		sr.Observe(s)
	}
	if sr.Recovered != 1 {
		t.Fatalf("recovered=%d, want 1 after window expiry", sr.Recovered)
	}
}
