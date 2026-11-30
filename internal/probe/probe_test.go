package probe

import (
	"bytes"
	"testing"

	"pairflow/internal/clock"
	"pairflow/internal/model"
)

// tsWriter builds minimal MPEG-TS bytes for scanner tests.
type tsWriter struct {
	buf       bytes.Buffer
	cc        map[uint16]byte
	pesPID    uint16
	nextPTS   int64
	keyEvery  int // mark an IDR keyframe every N PES packets
	pesCount  int
}

func newTSWriter() *tsWriter {
	return &tsWriter{cc: map[uint16]byte{}, pesPID: 0x010, keyEvery: 3}
}

func encodeTimestamp(pts int64) []byte {
	b := make([]byte, 5)
	b[0] = 0x21 | byte((pts>>29)&0x0E)
	b[1] = byte(pts >> 22)
	b[2] = byte(pts>>14) | 0x01 // bits 22..15 + marker
	b[3] = byte(pts >> 7)
	b[4] = byte(pts<<1) | 0x01 // bits 6..0 + marker
	return b
}

// writePES writes one PES packet, optionally preceded by filler packets.
func (w *tsWriter) writePES(pts int64, keyframe bool) {
	// ES body: AUD NAL then IDR or non-IDR NAL.
	var es []byte
	if keyframe {
		es = []byte{0x00, 0x00, 0x01, 0x09, 0x00, 0x00, 0x01, 0x65}
	} else {
		es = []byte{0x00, 0x00, 0x01, 0x09, 0x00, 0x00, 0x01, 0x61}
	}
	ts := encodeTimestamp(pts)
	pes := []byte{0x00, 0x00, 0x01, 0xE0, 0x00, 0x00, 0x80, 0x80, byte(5)}
	pes = append(pes, ts...)
	pes = append(pes, es...)
	// Pad to 184-byte payload.
	if len(pes) < 184 {
		pes = append(pes, make([]byte, 184-len(pes))...)
	}
	pkt := make([]byte, 188)
	pkt[0] = SyncByte
	pkt[0] = SyncByte
	pkt[1] = 0x40 | byte(w.pesPID>>8) // payload-unit-start + high PID bits
	pkt[2] = byte(w.pesPID)            // low 8 PID bits
	cc := w.cc[w.pesPID]
	pkt[3] = 0x10 | (cc & 0x0F) // payload-only, 4-bit continuity counter
	w.cc[w.pesPID] = cc + 1
	copy(pkt[4:], pes[:184])
	w.buf.Write(pkt)
	w.pesCount++
}

// corruptSync flips the sync byte of the given packet index.
func (w *tsWriter) corruptSync(packetIndex int) {
	off := packetIndex * TsPacketSize
	w.buf.Bytes()[off] = 0x00
}

func TestScanCleanSegment(t *testing.T) {
	w := newTSWriter()
	for i := 0; i < 6; i++ {
		pts := int64(i) * 3003 // ~33.37 ms per frame at 90 kHz
		w.writePES(pts, i%w.keyEvery == 0)
	}
	res, err := ScanReader(bytes.NewReader(w.buf.Bytes()), 0, "seg.ts")
	if err != nil {
		t.Fatal(err)
	}
	if res.Packets != 6 {
		t.Fatalf("packets = %d, want 6", res.Packets)
	}
	if !res.HasKeyframe {
		t.Fatal("expected keyframes")
	}
	if len(res.KeyframeIntervalsTicks) != 1 {
		t.Fatalf("keyframe intervals = %d, want 1", len(res.KeyframeIntervalsTicks))
	}
	if len(res.Issues) != 0 {
		t.Fatalf("unexpected issues: %+v", res.Issues)
	}
	if res.FirstPTS != 0 || res.LastPTS != 5*3003 {
		t.Fatalf("PTS range = %d..%d", res.FirstPTS, res.LastPTS)
	}
}

func TestScanTruncated(t *testing.T) {
	w := newTSWriter()
	w.writePES(0, true)
	w.writePES(3003, false)
	raw := w.buf.Bytes()
	raw = append(raw, SyncByte, 0x01, 0x00) // 3 trailing bytes only
	res, err := ScanReader(bytes.NewReader(raw), 2, "trunc.ts")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated {
		t.Fatal("expected truncation flag")
	}
	var found bool
	for _, is := range res.Issues {
		if is.Class == model.IssueTruncatedPacket && is.PacketOffset == 2*TsPacketSize {
			found = true
		}
	}
	if !found {
		t.Fatalf("truncation issue missing: %+v", res.Issues)
	}
}

func TestScanBadSyncLocatesOffset(t *testing.T) {
	w := newTSWriter()
	for i := 0; i < 4; i++ {
		w.writePES(int64(i)*3003, i == 0)
	}
	w.corruptSync(2)
	res, err := ScanReader(bytes.NewReader(w.buf.Bytes()), 1, "bad.ts")
	if err != nil {
		t.Fatal(err)
	}
	var bad *model.Issue
	for i := range res.Issues {
		if res.Issues[i].Class == model.IssueBadSync {
			bad = &res.Issues[i]
		}
	}
	if bad == nil {
		t.Fatalf("bad sync issue missing: %+v", res.Issues)
	}
	if bad.PacketOffset != 2*TsPacketSize || bad.PacketIndex != 2 {
		t.Fatalf("locator = offset %d index %d", bad.PacketOffset, bad.PacketIndex)
	}
}

func TestScanTimestampBackwards(t *testing.T) {
	w := newTSWriter()
	w.writePES(90000, true)
	w.writePES(93003, false)
	w.writePES(50000, false) // backwards without wrap
	res, err := ScanReader(bytes.NewReader(w.buf.Bytes()), 0, "back.ts")
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, is := range res.Issues {
		if is.Class == model.IssueTimestampBackwards {
			found = true
		}
	}
	if !found {
		t.Fatalf("backwards issue missing: %+v", res.Issues)
	}
}

func TestScanNoKeyframe(t *testing.T) {
	w := newTSWriter()
	for i := 0; i < 3; i++ {
		w.writePES(int64(i)*3003, false) // all non-IDR
	}
	res, err := ScanReader(bytes.NewReader(w.buf.Bytes()), 0, "nokf.ts")
	if err != nil {
		t.Fatal(err)
	}
	if res.HasKeyframe {
		t.Fatal("unexpected keyframe")
	}
	var found bool
	for _, is := range res.Issues {
		if is.Class == model.IssueNoKeyframe {
			found = true
		}
	}
	if !found {
		t.Fatalf("no-keyframe issue missing: %+v", res.Issues)
	}
}

func TestScanWrapAcross33Bit(t *testing.T) {
	w := newTSWriter()
	high := clock.WrapModulus - 6006
	w.writePES(high, true)
	w.writePES(high+3003, false)
	w.writePES(high+6006, false) // raw = 3000 after the 33-bit wrap
	res, err := ScanReader(bytes.NewReader(w.buf.Bytes()), 0, "wrap.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range res.Issues {
		if is.Class == model.IssueTimestampBackwards {
			t.Fatalf("wrap misclassified as backwards: %+v", is)
		}
	}
	want := clock.WrapModulus // third frame raw is 0, one wrap above origin
	if res.LastPTS != want {
		t.Fatalf("last PTS = %d, want %d", res.LastPTS, want)
	}
}

func TestPercentile95(t *testing.T) {
	r := &SegmentResult{KeyframeIntervalsTicks: []int64{3003, 3003, 9009, 3003, 3003}}
	got := r.Percentile95()
	// Largest gap is 9009 ticks ≈ 100 ms; p95 must select it.
	if got != clock.TicksToMillis(9009) {
		t.Fatalf("p95 = %d, want %d", got, clock.TicksToMillis(9009))
	}
}
