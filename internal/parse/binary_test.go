package parse

import (
	"encoding/binary"
	"testing"

	"metaflow/internal/manifest"
	"metaflow/internal/model"
)

// --- ID3 fixtures -------------------------------------------------------

func syncsafe(n int) []byte {
	return []byte{byte(n>>21) & 0x7f, byte(n>>14) & 0x7f, byte(n>>7) & 0x7f, byte(n) & 0x7f}
}

func id3Frame4(id string, body []byte) []byte {
	out := make([]byte, 10, 10+len(body))
	copy(out, id)
	copy(out[4:8], syncsafe(len(body)))
	copy(out[8:10], []byte{0, 0})
	return append(out, body...)
}

func id3Tag(body []byte) []byte {
	hdr := make([]byte, 10)
	copy(hdr, "ID3")
	hdr[3], hdr[4] = 4, 0
	copy(hdr[6:10], syncsafe(len(body)))
	return append(hdr, body...)
}

func timeFrame(ms uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, ms)
	return b
}

func TestID3FramesAndOffsets(t *testing.T) {
	f0 := id3Frame4("TIT2", timeFrame(1500))
	f1 := id3Frame4("TXXX", timeFrame(2500))
	tag := id3Tag(append(f0, f1...))
	recs := collect(t, manifest.TypeID3, 1000, "a.id3", tag)
	if len(recs) != 2 {
		t.Fatalf("got %d", len(recs))
	}
	if recs[0].SourceOffset != 10 || recs[1].SourceOffset != int64(10+len(f0)) {
		t.Fatalf("offsets=%d,%d", recs[0].SourceOffset, recs[1].SourceOffset)
	}
	if recs[0].SourceNs != 1_500_000_000 || recs[1].SourceNs != 2_500_000_000 {
		t.Fatalf("times=%d,%d", recs[0].SourceNs, recs[1].SourceNs)
	}
}

func TestID3TruncatedHeader(t *testing.T) {
	tag := id3Tag(id3Frame4("TIT2", timeFrame(1)))
	me := parseErr(t, manifest.TypeID3, 1000, "a.id3", tag[:7])
	if me.Code != model.CodeTruncatedHeader || me.Offset != 0 {
		t.Fatalf("err=%v", me)
	}
}

func TestID3FrameOverrunsTag(t *testing.T) {
	tag := id3Tag(id3Frame4("TIT2", timeFrame(1)))
	// Inflate the frame size so it overruns the tag but stays in file.
	tag[14], tag[15], tag[16], tag[17] = 0, 0, 0, 0x7f
	me := parseErr(t, manifest.TypeID3, 1000, "a.id3", tag)
	if me.Code != model.CodeInvalidLength || me.Offset != 10 {
		t.Fatalf("err=%v", me)
	}
}

func TestID3TagSizeOverrunsFile(t *testing.T) {
	tag := id3Tag(id3Frame4("TIT2", timeFrame(1)))
	tag[6], tag[7], tag[8], tag[9] = 0x7f, 0x7f, 0x7f, 0x7f
	me := parseErr(t, manifest.TypeID3, 1000, "a.id3", tag)
	if me.Code != model.CodeInvalidLength || me.Offset != 0 {
		t.Fatalf("err=%v", me)
	}
}

func TestID3RejectsNonSyncsafeTagSize(t *testing.T) {
	tag := id3Tag(id3Frame4("TIT2", timeFrame(1)))
	tag[6] = 0x80
	me := parseErr(t, manifest.TypeID3, 1000, "a.id3", tag)
	if me.Code != model.CodeInvalidLength || me.Offset != 6 {
		t.Fatalf("err=%v", me)
	}
}

func TestID3RejectsTruncatedFrameHeader(t *testing.T) {
	body := id3Frame4("TIT2", timeFrame(1))
	tag := id3Tag(append(body, 0x00, 0x00, 0x00))
	me := parseErr(t, manifest.TypeID3, 1000, "a.id3", tag)
	if me.Code != model.CodeTruncatedHeader {
		t.Fatalf("err=%v", me)
	}
}

// --- emsg fixtures ------------------------------------------------------

func emsgBox(version byte, timescale uint32, ticks uint64, msg string) []byte {
	var payload []byte
	payload = append(payload, version, 0, 0, 0)
	var n [4]byte
	if version == 0 {
		// v0: scheme_id_uri, value, timescale, presentation_time_delta, ...
		payload = append(payload, []byte("urn:test\x00value\x00")...)
		binary.BigEndian.PutUint32(n[:], timescale)
		payload = append(payload, n[:]...)
		binary.BigEndian.PutUint32(n[:], uint32(ticks))
		payload = append(payload, n[:]...)
		binary.BigEndian.PutUint32(n[:], 500)
		payload = append(payload, n[:]...)
		binary.BigEndian.PutUint32(n[:], 9)
		payload = append(payload, n[:]...)
	} else {
		// v1: timescale, presentation_time, duration, id, scheme, value, ...
		binary.BigEndian.PutUint32(n[:], timescale)
		payload = append(payload, n[:]...)
		var big [8]byte
		binary.BigEndian.PutUint64(big[:], ticks)
		payload = append(payload, big[:]...)
		binary.BigEndian.PutUint32(n[:], 500)
		payload = append(payload, n[:]...)
		binary.BigEndian.PutUint32(n[:], 9)
		payload = append(payload, n[:]...)
		payload = append(payload, []byte("urn:test\x00value\x00")...)
	}
	payload = append(payload, []byte(msg)...)
	out := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
	copy(out[4:8], "emsg")
	return append(out, payload...)
}

func freeBox(n int) []byte {
	out := make([]byte, 8+n)
	binary.BigEndian.PutUint32(out, uint32(8+n))
	copy(out[4:8], "free")
	return out
}

func TestEmsgV0AndV1(t *testing.T) {
	v0 := emsgBox(0, 1000, 1500, "a")
	v1 := emsgBox(1, 1000, 2500, "b")
	src := append(append(freeBox(4), v0...), v1...)
	recs := collect(t, manifest.TypeEmsg, 1000, "a.mp4", src)
	if len(recs) != 2 {
		t.Fatalf("got %d", len(recs))
	}
	if recs[0].SourceOffset != 12 || recs[0].SourceNs != 1_500_000_000 {
		t.Fatalf("rec0=%+v", recs[0])
	}
	if recs[1].SourceNs != 2_500_000_000 || recs[1].DurationNs != 500_000_000 {
		t.Fatalf("rec1=%+v", recs[1])
	}
	if recs[1].SourceEnd != int64(len(src)) {
		t.Fatalf("rec1 end=%d len=%d", recs[1].SourceEnd, len(src))
	}
}

func TestEmsgLengthOverflowReportedAtHeader(t *testing.T) {
	v := emsgBox(1, 1000, 1, "x")
	binary.BigEndian.PutUint32(v, 0xFFFFFFF0)
	me := parseErr(t, manifest.TypeEmsg, 1000, "a.mp4", v)
	if me.Code != model.CodeInvalidLength || me.Offset != 0 {
		t.Fatalf("err=%v", me)
	}
}

func TestEmsgRejectsZeroTimescale(t *testing.T) {
	me := parseErr(t, manifest.TypeEmsg, 1000, "a.mp4", emsgBox(1, 0, 1, "x"))
	if me.Code != model.CodeMalformedRecord {
		t.Fatalf("err=%v", me)
	}
}

func TestEmsgTruncatedHeader(t *testing.T) {
	me := parseErr(t, manifest.TypeEmsg, 1000, "a.mp4", []byte{0, 0, 0, 8, 'e'})
	if me.Code != model.CodeTruncatedHeader || me.Offset != 0 {
		t.Fatalf("err=%v", me)
	}
}

// --- SEI fixtures -------------------------------------------------------

func seiNAL(timestampMs uint32) []byte {
	payload := make([]byte, 0, 20+4)
	for i := 0; i < 16; i++ {
		payload = append(payload, byte(i))
	}
	var ts [4]byte
	binary.BigEndian.PutUint32(ts[:], timestampMs)
	payload = append(payload, ts[:]...)
	body := append([]byte{seiPayloadUserData, byte(len(payload))}, payload...)
	body = append(body, 0x80)
	nal := append([]byte{0x06}, body...)
	return append([]byte{0, 0, 0, 1}, nal...)
}

func TestSEIFindsUserData(t *testing.T) {
	prefix := []byte{0, 0, 0, 1, 0x65, 1, 2, 3} // an IDR NAL
	src := append(prefix, seiNAL(1500)...)
	recs := collect(t, manifest.TypeSEI, 1000, "a.h264", src)
	if len(recs) != 1 {
		t.Fatalf("got %d", len(recs))
	}
	if recs[0].SourceOffset != int64(len(prefix)) || recs[0].SourceNs != 1_500_000_000 {
		t.Fatalf("rec=%+v", recs[0])
	}
}

func TestSEILengthOverflowReportsSizeByte(t *testing.T) {
	src := []byte{0, 0, 1, 0x06, seiPayloadUserData, 200, 1, 2, 3, 0x80}
	me := parseErr(t, manifest.TypeSEI, 1000, "a.h264", src)
	if me.Code != model.CodeInvalidLength {
		t.Fatalf("err=%v", me)
	}
	// size byte lives at index 5
	if me.Offset != 5 {
		t.Fatalf("offset=%d want 5", me.Offset)
	}
}

func TestSEIEmulationPreventionKeepsOffsets(t *testing.T) {
	// Payload with two zero bytes followed by 0x03 must be unescaped, and a
	// deliberately bad length must still point at the physical size byte.
	payload := []byte{0, 0, 0x03, 0, 0, 0x03, 1, 2}
	body := []byte{0x06, seiPayloadUserData, byte(len(payload))}
	escaped := append(body, payload...)
	escaped = append(escaped, 0x80)
	src := append([]byte{0, 0, 0, 1}, escaped...)
	// Declared size 8 but unescaped payload is 6 -> overrun by 2.
	me := parseErr(t, manifest.TypeSEI, 1000, "a.h264", src)
	if me.Code != model.CodeInvalidLength {
		t.Fatalf("err=%v", me)
	}
	if me.Offset != 6 { // 4-byte start code, NAL hdr, type, size
		t.Fatalf("offset=%d", me.Offset)
	}
}

func TestSEITruncatedSizeField(t *testing.T) {
	src := []byte{0, 0, 1, 0x06, seiPayloadUserData}
	me := parseErr(t, manifest.TypeSEI, 1000, "a.h264", src)
	if me.Code != model.CodeTruncatedHeader {
		t.Fatalf("err=%v", me)
	}
}
