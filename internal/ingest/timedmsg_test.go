package ingest

import (
	"encoding/binary"
	"testing"

	"archivist/internal/diag"
)

// buildID3 synthesises an ID3v2.3 tag with the archivist timing frames.
func buildID3(startMS, durMS int64) []byte {
	var body []byte
	addText := func(id, text string) {
		frame := make([]byte, 10)
		copy(frame, id)
		binary.BigEndian.PutUint32(frame[4:8], uint32(len(text)+1))
		frame = append(frame, 0) // ISO-8859-1
		frame = append(frame, text...)
		body = append(body, frame...)
	}
	addText("TXXX", "ARCHIVE_TS_MS\x00"+itoa(startMS))
	addText("TXXX", "ARCHIVE_DUR_MS\x00"+itoa(durMS))
	addText("TIT2", "Reel 12A")
	header := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0}
	putSyncsafe(header[6:], len(body))
	return append(header, body...)
}

// escapeRBSP inserts emulation prevention bytes before 0x00 0x00 {00,01,02,03}
// sequences so payload bytes never look like Annex B start codes.
func escapeRBSP(b []byte) []byte {
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c <= 0x03 {
			out = append(out, 0x03)
			zeros = 0
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func putSyncsafe(b []byte, v int) {
	b[0] = byte(v>>21) & 0x7f
	b[1] = byte(v>>14) & 0x7f
	b[2] = byte(v>>7) & 0x7f
	b[3] = byte(v) & 0x7f
}

// buildEmsg builds a version-0 emsg box.
func buildEmsg(timescale, startTicks, durTicks uint32, scheme, value string, data []byte) []byte {
	payload := make([]byte, 0, 64)
	payload = append(payload, 0, 0, 0, 0) // version 0, flags 0
	payload = append(payload, scheme...)
	payload = append(payload, 0)
	payload = append(payload, value...)
	payload = append(payload, 0)
	var nums [16]byte
	binary.BigEndian.PutUint32(nums[0:4], timescale)
	binary.BigEndian.PutUint32(nums[4:8], startTicks)
	binary.BigEndian.PutUint32(nums[8:12], durTicks)
	binary.BigEndian.PutUint32(nums[12:16], 1)
	payload = append(payload, nums[:]...)
	payload = append(payload, data...)
	box := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(box[0:4], uint32(8+len(payload)))
	copy(box[4:8], "emsg")
	return append(box, payload...)
}

// buildSEINAL builds an H.264 SEI NAL with one user-data unregistered message.
func buildSEINAL(uuid []byte, startNanos, durNanos uint64, payload string) []byte {
	msg := make([]byte, 0, 32+len(payload))
	msg = append(msg, uuid...)
	var nums [16]byte
	binary.BigEndian.PutUint64(nums[0:8], startNanos)
	binary.BigEndian.PutUint64(nums[8:16], durNanos)
	msg = append(msg, nums[:]...)
	msg = append(msg, payload...)
	escaped := escapeRBSP(msg)
	nal := []byte{0x00, 0x00, 0x00, 0x01, 0x06} // start code + SEI NAL header
	nal = append(nal, 0x05)                     // payload type 5
	nal = append(nal, byte(len(msg)))           // payload size counts unescaped RBSP bytes
	nal = append(nal, escaped...)
	nal = append(nal, 0x80) // rbsp trailing bits
	return nal
}

func TestParseID3(t *testing.T) {
	res := ParseID3(buildID3(1500, 250), TrackID3, "m/id3.bin", "dig", 90000)
	if len(res.Events) != 1 || res.Bad != 0 {
		t.Fatalf("res=%+v", res)
	}
	ev := res.Events[0]
	if ev.Range.Start != 135000 || ev.Range.End != 157500 {
		t.Fatalf("range %+v", ev.Range)
	}
	if ev.Type != "id3" || ev.Track != TrackID3 {
		t.Fatalf("event %+v", ev)
	}
}

func TestParseID3TruncatedAndCorrupt(t *testing.T) {
	full := buildID3(100, 100)
	res := ParseID3(full[:len(full)-5], TrackID3, "f", "dig", 0)
	if res.Bad != 1 || res.First().Kind != diag.KindTruncated {
		t.Fatalf("truncated tag: %+v", res.First())
	}
	if res.First().Offset != 0 {
		t.Fatalf("offset %d", res.First().Offset)
	}

	bad := append([]byte("NOPE"), full...)
	res = ParseID3(bad, TrackID3, "f", "dig", 0)
	if res.Bad != 1 || res.First().Kind != diag.KindCorrupt || res.First().Offset != 0 {
		t.Fatalf("bad header: %+v", res.First())
	}

	// Invalid syncsafe size (high bit set).
	bad = append([]byte{}, full...)
	bad[6] = 0x80
	res = ParseID3(bad, TrackID3, "f", "dig", 0)
	if res.Bad != 1 || res.First().Kind != diag.KindInvalidLength || res.First().Offset != 6 {
		t.Fatalf("bad size: %+v", res.First())
	}
}

func TestParseID3Empty(t *testing.T) {
	res := ParseID3(nil, TrackID3, "f", "dig", 0)
	if res.Bad != 1 || res.First().Kind != diag.KindTruncated {
		t.Fatalf("%+v", res.First())
	}
}

func TestParseEmsg(t *testing.T) {
	var data []byte
	data = append(data, buildEmsg(90000, 90000, 180000, "urn:arch:cue", "c1", []byte("SCTE"))...)
	data = append(data, 0, 0, 0, 8, 'f', 'r', 'e', 'e') // an unrelated box is skipped
	data = append(data, buildEmsg(90000, 450000, 0, "urn:arch:cue", "c2", nil)...)
	res := ParseEmsg(data, TrackEmsg, "m/emsg.bin", "dig", 90000)
	if res.Bad != 0 || len(res.Events) != 2 {
		t.Fatalf("res=%+v", res)
	}
	if res.Events[0].Range.Start != 90000 || res.Events[0].Range.End != 270000 {
		t.Fatalf("event0 range %+v", res.Events[0].Range)
	}
	if res.Events[1].Range.Start != 450000 || res.Events[1].Range.End != 450000 {
		t.Fatalf("event1 range %+v", res.Events[1].Range)
	}
}

func TestParseEmsgOutOfBounds(t *testing.T) {
	// A box declaring a size past the buffer is truncated.
	box := buildEmsg(90000, 0, 90000, "s", "v", nil)
	box[0], box[1], box[2], box[3] = 0, 0, 0xFF, 0xFF
	res := ParseEmsg(box, TrackEmsg, "f", "dig", 90000)
	if res.Bad != 1 || res.First().Kind != diag.KindTruncated {
		t.Fatalf("first=%+v", res.First())
	}

	// Zero timescale is out of range and recoverable; a later valid box is
	// still parsed.
	var data []byte
	data = append(data, buildEmsg(0, 0, 1, "s", "bad", nil)...)
	data = append(data, buildEmsg(90000, 0, 90000, "s", "good", nil)...)
	res = ParseEmsg(data, TrackEmsg, "f", "dig", 90000)
	if res.Bad != 1 || len(res.Events) != 1 {
		t.Fatalf("bad=%d events=%d first=%v", res.Bad, len(res.Events), res.First())
	}
	if res.First().Kind != diag.KindOutOfRange {
		t.Fatalf("kind=%s", res.First().Kind)
	}

	// Unknown version is recoverable.
	if _, err := decodeEmsg([]byte{9, 0, 0, 0}, 0, 90000); err == nil {
		t.Fatal("unknown version accepted")
	}
}

func TestParseSEI(t *testing.T) {
	uuid := archiveSEIUUID
	data := buildSEINAL(uuid, 2_000_000_000, 1_000_000_000, "chapter=2")
	// Append a non-SEI NAL (IDR) that must be ignored.
	data = append(data, 0, 0, 0, 1, 0x65, 0x88, 0x84)
	res := ParseSEI(data, TrackSEI, "v/h264.bin", "dig", "h264")
	if res.Bad != 0 || len(res.Events) != 1 {
		t.Fatalf("res=%+v", res)
	}
	ev := res.Events[0]
	if ev.Range.Start != 180000 || ev.Range.End != 270000 {
		t.Fatalf("range %+v", ev.Range)
	}
	if ev.Codec != "h264" {
		t.Fatalf("codec %q", ev.Codec)
	}
}

func TestParseSEILengthOverrun(t *testing.T) {
	// Declared SEI payload size exceeds the NAL.
	nal := []byte{0, 0, 0, 1, 0x06, 0x05, 0x7F, 0x01, 0x02}
	res := ParseSEI(nal, TrackSEI, "f", "dig", "h264")
	if res.Bad != 1 || res.First().Kind != diag.KindInvalidLength {
		t.Fatalf("first=%+v", res.First())
	}
	if res.First().Offset != 6 {
		t.Fatalf("offset=%d", res.First().Offset)
	}
}

func TestDebugSEI(t *testing.T) {
	u := make([]byte, 16)
	d := buildSEINAL(u, 1, 1, "other vendor")
	t.Logf("len=%d % x", len(d), d)
	t.Logf("nals=%+v", annexBNALs(d))
	pc := d[4:]
	t.Logf("unescaped=% x", unescapeRBSP(pc))
}

func TestParseSEIForeignUUIDIgnored(t *testing.T) {
	uuid := make([]byte, 16)
	data := buildSEINAL(uuid, 1, 1, "other vendor")
	res := ParseSEI(data, TrackSEI, "f", "dig", "h264")
	if res.Bad != 0 || len(res.Events) != 0 {
		t.Fatalf("foreign uuid produced %+v", res)
	}
}

func TestParseSEIH265(t *testing.T) {
	uuid := archiveSEIUUID
	h264 := buildSEINAL(uuid, 1_000_000_000, 0, "x")
	// Convert the 1-byte H.264 NAL header to a 2-byte H.265 prefix SEI (39).
	h265 := []byte{0, 0, 0, 1, 39 << 1, 0x01}
	h265 = append(h265, h264[5:]...)
	res := ParseSEI(h265, TrackSEI, "f", "dig", "h265")
	if len(res.Events) != 1 || res.Bad != 0 {
		t.Fatalf("res=%+v", res)
	}
	if res.Events[0].Codec != "h265" {
		t.Fatalf("codec %q", res.Events[0].Codec)
	}
}

func TestID3OverflowTiming(t *testing.T) {
	res := ParseID3(buildID3Raw("99999999999999999999", "0"), TrackID3, "f", "dig", 0)
	if res.Bad != 1 || res.First().Kind != diag.KindOverflow {
		t.Fatalf("bad=%d first=%+v", res.Bad, res.First())
	}
}

func buildID3Raw(startMS, durMS string) []byte {
	var body []byte
	addText := func(id, text string) {
		frame := make([]byte, 10)
		copy(frame, id)
		binary.BigEndian.PutUint32(frame[4:8], uint32(len(text)+1))
		frame = append(frame, 0)
		frame = append(frame, text...)
		body = append(body, frame...)
	}
	addText("TXXX", "ARCHIVE_TS_MS\x00"+startMS)
	addText("TXXX", "ARCHIVE_DUR_MS\x00"+durMS)
	header := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0}
	putSyncsafe(header[6:], len(body))
	return append(header, body...)
}
