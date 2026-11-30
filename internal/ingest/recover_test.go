package ingest

import (
	"bytes"
	"strings"
	"testing"
)

func logText() string {
	var b strings.Builder
	b.WriteString("# retransmit log\n")
	for i := 0; i < 10; i++ {
		if i == 3 || i == 4 {
			continue // lost packets restored below
		}
		b.WriteString(EncodeRec(0x100, uint32(i), uint8(i%16), bytes.Repeat([]byte{byte(i)}, 187)))
		b.WriteString("\n")
	}
	// Retransmissions for 3 and 4, 3 duplicated.
	b.WriteString(EncodeRec(0x100, 3, 3, bytes.Repeat([]byte{3}, 187)) + "\n")
	b.WriteString(EncodeRec(0x100, 3, 3, bytes.Repeat([]byte{3}, 187)) + "\n")
	b.WriteString(EncodeRec(0x100, 4, 4, bytes.Repeat([]byte{4}, 187)) + "\n")
	return b.String()
}

func parse(t *testing.T, s string) *Log {
	t.Helper()
	l, err := ParseLog(strings.NewReader(s))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func observed(seqs ...uint32) []SeqSource {
	out := make([]SeqSource, len(seqs))
	for i, s := range seqs {
		out[i] = SeqSource{PID: 0x100, Seq: s, CC: uint8(s % 16)}
	}
	return out
}

func TestRecoverFillsBurst(t *testing.T) {
	l := parse(t, logText())
	// Primary stream is missing 3 and 4 (consecutive burst).
	rec, rep := Recover(0x100, observed(0, 1, 2, 5, 6, 7, 8, 9), l)
	if rep.LostBefore != 2 {
		t.Fatalf("lost before = %d", rep.LostBefore)
	}
	if rep.LostAfter != 0 {
		t.Fatalf("lost after = %d", rep.LostAfter)
	}
	if rep.Retransmitted != 2 {
		t.Fatalf("retransmitted = %d", rep.Retransmitted)
	}
	if len(rec) != 2 || rec[0].Seq != 3 || rec[1].Seq != 4 {
		t.Fatalf("recovered = %+v", rec)
	}
	if rate := rep.RecoveryRate(); rate != 1 {
		t.Fatalf("recovery rate = %v", rate)
	}
	if _, ok := rep.FirstGap(); ok {
		t.Fatal("unexpected gap")
	}
}

func TestRecoverDuplicateCountedOnce(t *testing.T) {
	l := parse(t, logText())
	rep := Report{}
	_, rep = Recover(0x100, observed(0, 1, 2, 5, 6, 7, 8, 9), l)
	if rep.Retransmitted != 2 {
		t.Fatalf("duplicate log entry inserted twice: retransmitted=%d", rep.Retransmitted)
	}
	// Now make the primary stream already contain seq 3; the log copy must
	// not be re-inserted.
	rec, rep2 := Recover(0x100, observed(0, 1, 2, 3), l)
	if rep2.Retransmitted == 0 {
		// 4 is still missing and should be restored.
		t.Fatalf("expected seq 4 recovery")
	}
	for _, r := range rec {
		if r.Seq == 3 {
			t.Fatalf("seq 3 retransmitted although already present")
		}
	}
}

func TestRecoverMissingRetransmitKeepsGap(t *testing.T) {
	// Nothing in the log for seq 5 (remove by using a custom log).
	var b strings.Builder
	for i := 0; i < 10; i++ {
		if i == 5 {
			continue
		}
		b.WriteString(EncodeRec(0x100, uint32(i), uint8(i%16), bytes.Repeat([]byte{byte(i)}, 187)) + "\n")
	}
	l := parse(t, b.String())
	_, rep := Recover(0x100, observed(0, 1, 2, 3, 4, 6, 7, 8, 9), l)
	if rep.LostAfter != 1 {
		t.Fatalf("lost after = %d", rep.LostAfter)
	}
	g, ok := rep.FirstGap()
	if !ok {
		t.Fatal("expected gap")
	}
	if g.First != 5 || g.Missing != 1 {
		t.Fatalf("gap = %+v", g)
	}
	if rate := rep.RecoveryRate(); rate != 0 {
		t.Fatalf("recovery rate = %v", rate)
	}
}

func TestRecoverDuplicatePrimary(t *testing.T) {
	_, rep := Recover(0x100, observed(0, 1, 1, 2, 3, 4, 5, 6, 7, 8, 9), nil)
	if rep.Received != 10 {
		t.Fatalf("received = %d, duplicates must not double count", rep.Received)
	}
	if rep.Duplicates != 1 {
		t.Fatalf("duplicates = %d", rep.Duplicates)
	}
}

func TestRecoverTruncatedRetransmitIgnored(t *testing.T) {
	var b strings.Builder
	b.WriteString(EncodeRec(0x100, 0, 0, bytes.Repeat([]byte{0}, 187)) + "\n")
	b.WriteString(EncodeRec(0x100, 2, 2, bytes.Repeat([]byte{2}, 187)) + "\n")
	// seq 1 retransmission is truncated (100 bytes).
	b.WriteString(EncodeRec(0x100, 1, 1, bytes.Repeat([]byte{1}, 100)) + "\n")
	l := parse(t, b.String())
	_, rep := Recover(0x100, observed(0, 2), l)
	if rep.Retransmitted != 0 {
		t.Fatalf("truncated retransmission was inserted: %d", rep.Retransmitted)
	}
	g, ok := rep.FirstGap()
	if !ok || g.First != 1 {
		t.Fatalf("gap = %+v ok=%v", g, ok)
	}
}

func TestParseLogBadLines(t *testing.T) {
	src := "# c\nnot a record\n0x100 1 1 zz\n0x100 2 2 " + strings.Repeat("aa", 187) + "\n"
	l := parse(t, src)
	if l.Bad != 2 {
		t.Fatalf("bad = %d", l.Bad)
	}
	if l.FirstBad != 2 {
		t.Fatalf("first bad = %d", l.FirstBad)
	}
	if len(l.ByPID[0x100]) != 1 {
		t.Fatalf("valid records = %d", len(l.ByPID[0x100]))
	}
}

func TestBuildAssemblesPackets(t *testing.T) {
	l := parse(t, logText())
	var primary []Rec
	for _, i := range []int{0, 1, 2, 5, 6, 7, 8, 9} {
		primary = append(primary, Rec{PID: 0x100, Seq: uint32(i), CC: uint8(i % 16), Payload: bytes.Repeat([]byte{byte(i)}, 187)})
	}
	out, gaps, err := Build(0x100, primary, l)
	if err != nil {
		t.Fatal(err)
	}
	if len(gaps) != 0 {
		t.Fatalf("gaps = %+v", gaps)
	}
	if len(out) != 10*188 {
		t.Fatalf("built %d bytes, want %d", len(out), 10*188)
	}
	// Verify ordering: packet i carries byte value i.
	for i := 0; i < 10; i++ {
		pkt := out[i*188 : (i+1)*188]
		if pkt[0] != 0x47 {
			t.Fatalf("packet %d missing sync byte", i)
		}
		if pkt[1] != byte(i) {
			t.Fatalf("packet %d carries %d, want %d", i, pkt[1], i)
		}
	}
}

func TestGapError(t *testing.T) {
	g := Gap{PID: 0x101, Missing: 3, First: 7, Last: 9}
	msg := g.Error()
	if !strings.Contains(msg, "0x0101") || !strings.Contains(msg, "first missing seq 7") {
		t.Fatalf("gap message = %q", msg)
	}
}

func TestReportRecoveryRate(t *testing.T) {
	r := Report{LostBefore: 200, LostAfter: 1}
	if got := r.RecoveryRate(); got < 0.994 || got > 0.996 {
		t.Fatalf("rate = %v", got)
	}
	empty := Report{}
	if empty.RecoveryRate() != 1 {
		t.Fatal("no-loss report should be 100%")
	}
}
