package ingest

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/asticode/go-astits"
)

// buildStream muxes n samples for one video PID and returns the TS bytes.
func buildStream(t *testing.T, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	m := astits.NewMuxer(context.Background(), &buf)
	pid := uint16(0x100)
	if err := m.AddElementaryStream(astits.PMTElementaryStream{ElementaryPID: pid, StreamType: astits.StreamTypeH264Video}); err != nil {
		t.Fatal(err)
	}
	m.SetPCRPID(pid)
	for i := 0; i < n; i++ {
		// 40 bytes keeps each PES inside one or two packets.
		_, err := m.WriteData(&astits.MuxerData{
			PID: pid,
			PES: &astits.PESData{
				Header: &astits.PESHeader{StreamID: 0xe0, OptionalHeader: &astits.PESOptionalHeader{
					PTSDTSIndicator: astits.PTSDTSIndicatorOnlyPTS,
					PTS:             &astits.ClockReference{Base: int64(90000 + i*3000)},
				}},
				Data: bytes.Repeat([]byte{byte(i)}, 40),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

func TestScanPackets(t *testing.T) {
	ts := buildStream(t, 10)
	s, err := Scan(ts)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Control) == 0 {
		t.Fatal("no PAT/PMT packets found")
	}
	if len(s.Packets) == 0 {
		t.Fatal("no media packets found")
	}
	if s.BadTail != 0 {
		t.Fatalf("bad tail = %d", s.BadTail)
	}
	for _, p := range s.Packets {
		pid, has, cc, ok := ParseTSHeader(p.Raw)
		if !ok || pid != p.PID || !has || cc != p.CC {
			t.Fatalf("header mismatch: %+v parsed pid=%x has=%v cc=%d", p, pid, has, cc)
		}
	}
	if len(s.ByPID[0x100]) == 0 {
		t.Fatal("video PID not indexed")
	}
}

func TestScanRejectsBadSync(t *testing.T) {
	ts := append([]byte(nil), buildStream(t, 2)...)
	ts[0] = 0x00
	if _, err := Scan(ts); err == nil {
		t.Fatal("expected sync error")
	}
}

// makeLog serialises every packet of pid from ts as a retransmission log.
func makeLog(t *testing.T, s *Stream, pid uint16, skip map[uint32]bool) *Log {
	t.Helper()
	var b strings.Builder
	for _, p := range s.ByPID[pid] {
		if skip[p.Seq] {
			continue
		}
		b.WriteString(EncodeRec(pid, p.Seq, p.CC, p.Raw[1:]))
		b.WriteString("\n")
	}
	l, err := ParseLog(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// dropSeq removes packets with the given sequences from a TS byte stream.
func dropSeq(s *Stream, pid uint16, seqs map[uint32]bool) []byte {
	var out []byte
	for _, p := range s.Control {
		out = append(out, p.Raw...)
	}
	for _, p := range s.Packets {
		if p.PID == pid && seqs[p.Seq] {
			continue
		}
		out = append(out, p.Raw...)
	}
	return out
}

func TestRebuildRecoversBurst(t *testing.T) {
	ts := buildStream(t, 12)
	full, err := Scan(ts)
	if err != nil {
		t.Fatal(err)
	}
	video := full.ByPID[0x100]
	if len(video) < 12 {
		t.Fatalf("video packets = %d", len(video))
	}
	// Lose a burst of 3 consecutive video packets in the middle.
	start := len(video) / 3
	lost := map[uint32]bool{}
	for i := 0; i < 3 && start+i < len(video); i++ {
		lost[video[start+i].Seq] = true
	}
	primary := dropSeq(full, 0x100, lost)

	// Log contains all packets, so the lost burst can be restored.
	log := makeLog(t, full, 0x100, nil)
	rebuilt, rep, err := Rebuild(primary, log)
	if err != nil {
		t.Fatal(err)
	}
	if rep.LostBefore == 0 {
		t.Fatal("expected holes before recovery")
	}
	if rep.LostAfter != 0 {
		t.Fatalf("lost after = %d, gaps=%+v", rep.LostAfter, rep.Gaps)
	}
	if rep.Retransmitted < 3 {
		t.Fatalf("retransmitted = %d", rep.Retransmitted)
	}
	if rate := rep.RecoveryRate(); rate != 1 {
		t.Fatalf("recovery rate = %v", rate)
	}
	if got := len(rebuilt) % 188; got != 0 {
		t.Fatalf("rebuilt stream not packet aligned: %d", got)
	}
	if len(rebuilt) != len(ts) {
		t.Fatalf("rebuilt %d bytes, original %d", len(rebuilt), len(ts))
	}
	// Every original packet must be present exactly once by (pid,seq).
	rebuiltScan, err := Scan(rebuilt)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[uint32]int{}
	for _, p := range rebuiltScan.ByPID[0x100] {
		seen[p.Seq]++
	}
	for _, p := range video {
		if seen[p.Seq] != 1 {
			t.Fatalf("seq %d appears %d times after rebuild", p.Seq, seen[p.Seq])
		}
	}
}

func TestRebuildDuplicateRetransmit(t *testing.T) {
	ts := buildStream(t, 8)
	full, _ := Scan(ts)
	video := full.ByPID[0x100]
	lost := map[uint32]bool{video[2].Seq: true}
	primary := dropSeq(full, 0x100, lost)
	log := makeLog(t, full, 0x100, nil)
	// Duplicate the log entry for the lost packet.
	dup := video[2]
	log.Recs = append(log.Recs, Rec{PID: 0x100, Seq: dup.Seq, CC: dup.CC, Payload: dup.Raw[1:]})
	log.ByPID[0x100] = append(log.ByPID[0x100], Rec{PID: 0x100, Seq: dup.Seq, CC: dup.CC, Payload: dup.Raw[1:]})

	rebuilt, rep, err := Rebuild(primary, log)
	if err != nil {
		t.Fatal(err)
	}
	if rep.LostAfter != 0 {
		t.Fatalf("lost after = %d", rep.LostAfter)
	}
	scan, err := Scan(rebuilt)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, p := range scan.ByPID[0x100] {
		if p.Seq == video[2].Seq {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("restored packet inserted %d times", count)
	}
}

func TestRebuildMissingRetransmitGap(t *testing.T) {
	ts := buildStream(t, 8)
	full, _ := Scan(ts)
	video := full.ByPID[0x100]
	// Lose a packet mid-stream and omit it from the log; the surrounding
	// packets still reveal the hole through their continuity counters.
	target := video[len(video)/2].Seq
	lost := map[uint32]bool{target: true}
	primary := dropSeq(full, 0x100, lost)
	log := makeLog(t, full, 0x100, lost)
	_, rep, err := Rebuild(primary, log)
	if err != nil {
		t.Fatal(err)
	}
	if rep.LostAfter == 0 {
		t.Fatal("expected unrecovered gap")
	}
	g, ok := rep.FirstGap()
	if !ok {
		t.Fatal("expected gap record")
	}
	if g.First != target || g.Missing != 1 {
		t.Fatalf("gap = %+v, want first=%d", g, target)
	}
}

func TestControlPIDs(t *testing.T) {
	if !ControlPIDs(0) || !ControlPIDs(0x1000) || !ControlPIDs(0x1fff) {
		t.Fatal("control PID detection failed")
	}
	if ControlPIDs(0x100) {
		t.Fatal("video PID misclassified as control")
	}
}

func TestScanRepairsReordering(t *testing.T) {
	ts := buildStream(t, 20)
	s, err := Scan(ts)
	if err != nil {
		t.Fatal(err)
	}
	video := s.ByPID[0x100]
	if len(video) < 4 {
		t.Fatalf("video packets = %d", len(video))
	}
	// Swap two adjacent video packets in the capture.
	a, b := -1, -1
	want := 0
	for i := 0; i+188 <= len(ts); i += 188 {
		pid := uint16(ts[i+1]&0x1f)<<8 | uint16(ts[i+2])
		if pid == 0x100 {
			if want == 2 {
				a = i
			}
			if want == 3 {
				b = i
				break
			}
			want++
		}
	}
	if a < 0 || b < 0 {
		t.Fatal("could not locate video packets")
	}
	swapped := append([]byte(nil), ts...)
	tmp := append([]byte(nil), swapped[a:a+188]...)
	copy(swapped[a:a+188], swapped[b:b+188])
	copy(swapped[b:b+188], tmp)

	s2, err := Scan(swapped)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Reordered != 1 {
		t.Fatalf("reorder events = %d", s2.Reordered)
	}
	got := s2.ByPID[0x100]
	if len(got) != len(video) {
		t.Fatalf("packet count changed: %d vs %d", len(got), len(video))
	}
	for i := range got {
		if got[i].Seq != video[i].Seq {
			t.Fatalf("packet %d out of sequence: %d vs %d", i, got[i].Seq, video[i].Seq)
		}
		if !bytes.Equal(got[i].Raw, video[i].Raw) {
			t.Fatalf("packet %d payload moved", i)
		}
	}
}
