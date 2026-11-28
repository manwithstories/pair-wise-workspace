package fixture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"strconv"

	"archivist/internal/clock"
)

// buildSubtitles writes a well-formed WEBVTT file with dense cues per segment
// and one cue straddling a boundary, which must land in the segment where it
// starts.
func buildSubtitles(cfg Config, rng *rand.Rand) []byte {
	var b bytes.Buffer
	b.WriteString("WEBVTT\n\nNOTE generated archival subtitles\n\n")
	step := cfg.SegmentTicks / cuesPerSegment
	seq := 1
	for i := 0; i < cfg.Segments; i++ {
		for c := 0; c < cuesPerSegment; c++ {
			start := clock.Ticks(int64(i)*cfg.SegmentTicks + int64(c)*step)
			end := start + clock.Ticks(step-1)
			fmt.Fprintf(&b, "%d\n%s --> %s\nReel %d cue %d.%02d\n\n", seq,
				formatVTT(start), formatVTT(end), i, c/10, c%10)
			seq++
		}
	}
	// A cross-boundary cue starting at the midpoint of segment 3.
	start := clock.Ticks(3*cfg.SegmentTicks + cfg.SegmentTicks/2)
	fmt.Fprintf(&b, "cross\n%s --> %s\nBoundary cue\n\n", formatVTT(start), formatVTT(start+clock.Ticks(cfg.SegmentTicks)))
	_ = rng
	return b.Bytes()
}

// truncateSubtitle cuts the file in the middle of the final cue's timing line,
// which cannot be repaired by skipping trailing whitespace. The parser reports
// a recoverable truncation at that byte and retains every earlier cue.
func truncateSubtitle(data []byte) ([]byte, int64) {
	marker := []byte(" --> ")
	idx := bytes.LastIndex(data, marker)
	if idx < 0 {
		return data, 0
	}
	cut := idx + 2 // inside the arrow
	return data[:cut], int64(cut)
}

func formatVTT(ticks clock.Ticks) string {
	ms := int64(ticks) / (clock.Timescale / 1000)
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, (ms/60000)%60, (ms/1000)%60, ms%1000)
}

// buildID3 writes an ID3v2.3 tag carrying archival timing frames. The tag sits
// at the midpoint of the timeline so it lands in the middle representation's
// eighth segment.
func buildID3(cfg Config) []byte {
	var out []byte
	perMS := clock.Timescale / 1000
	durMS := int64(cfg.SegmentTicks) / perMS
	for i := 0; i < cfg.Segments; i++ {
		var body []byte
		addFrame := func(id, text string) {
			frame := make([]byte, 10)
			copy(frame, id)
			binary.BigEndian.PutUint32(frame[4:8], uint32(len(text)+1))
			frame = append(frame, 0)
			frame = append(frame, text...)
			body = append(body, frame...)
		}
		startMS := int64(i) * durMS
		addFrame("TXXX", "ARCHIVE_TS_MS\x00"+strconv.FormatInt(startMS, 10))
		addFrame("TXXX", "ARCHIVE_DUR_MS\x00"+strconv.FormatInt(durMS, 10))
		addFrame("TIT2", fmt.Sprintf("Archive reel 37 chapter %02d", i))
		header := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0}
		putSyncsafe(header[6:], len(body))
		out = append(out, header...)
		out = append(out, body...)
	}
	return out
}

func putSyncsafe(b []byte, v int) {
	b[0] = byte(v>>21) & 0x7f
	b[1] = byte(v>>14) & 0x7f
	b[2] = byte(v>>7) & 0x7f
	b[3] = byte(v) & 0x7f
}

// buildEmsgTrack emits one emsg per segment and, when damaged, one emsg whose
// declared length runs past the end of the file.
func buildEmsgTrack(cfg Config) ([]byte, bool) {
	var out bytes.Buffer
	for i := 0; i < cfg.Segments; i++ {
		base := uint32(i) * uint32(cfg.SegmentTicks)
		half := uint32(cfg.SegmentTicks / 2)
		out.Write(buildEmsgBox(uint32(clock.Timescale), base, half, "urn:arch:chapter", fmt.Sprintf("ch-%02d", i), []byte("chapter")))
		out.Write(buildEmsgBox(uint32(clock.Timescale), base+half, half, "urn:arch:ad", fmt.Sprintf("ad-%02d", i), []byte("ad")))
	}
	if !cfg.Damage.EmsgOutOfRange {
		return out.Bytes(), false
	}
	box := buildEmsgBox(uint32(clock.Timescale), uint32(cfg.Segments*int(cfg.SegmentTicks)), 0, "urn:arch:chapter", "beyond", nil)
	// Claim a size far larger than the bytes present: out-of-range on read.
	binary.BigEndian.PutUint32(box[0:4], 1<<20)
	out.Write(box)
	return out.Bytes(), true
}

func buildEmsgBox(timescale, start, dur uint32, scheme, value string, data []byte) []byte {
	payload := make([]byte, 0, 64)
	payload = append(payload, 0, 0, 0, 0)
	payload = append(payload, scheme...)
	payload = append(payload, 0)
	payload = append(payload, value...)
	payload = append(payload, 0)
	var nums [16]byte
	binary.BigEndian.PutUint32(nums[0:4], timescale)
	binary.BigEndian.PutUint32(nums[4:8], start)
	binary.BigEndian.PutUint32(nums[8:12], dur)
	binary.BigEndian.PutUint32(nums[12:16], 1)
	payload = append(payload, nums[:]...)
	payload = append(payload, data...)
	box := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(box[0:4], uint32(8+len(payload)))
	copy(box[4:8], "emsg")
	return append(box, payload...)
}

// buildSEITrack emits an Annex B stream with one SEI per segment and, when
// damaged, a NAL whose SEI length field exceeds the NAL body.
func buildSEITrack(cfg Config) ([]byte, bool) {
	var out bytes.Buffer
	for i := 0; i < cfg.Segments; i++ {
		halfTicks := cfg.SegmentTicks / 2
		startNanos := uint64(i) * uint64(cfg.SegmentTicks) * 1e9 / uint64(clock.Timescale)
		durNanos := uint64(halfTicks) * 1e9 / uint64(clock.Timescale)
		out.Write(buildSEINAL(archiveSEIUUID, startNanos, durNanos, fmt.Sprintf("chapter=%d", i)))
		out.Write(buildSEINAL(archiveSEIUUID, startNanos+durNanos, durNanos, fmt.Sprintf("marker=%d", i)))
	}
	if !cfg.Damage.SEIOverrun {
		return out.Bytes(), false
	}
	// A SEI NAL declaring 0x7F payload bytes while only a few follow.
	out.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x06, 0x05, 0x7F, 0x00, 0x01})
	return out.Bytes(), true
}

// buildSEINAL builds a 4-byte-start-code H.264 SEI NAL carrying one
// user-data-unregistered message with the archive UUID.
func buildSEINAL(uuid []byte, startNanos, durNanos uint64, payload string) []byte {
	msg := make([]byte, 0, 32+len(payload))
	msg = append(msg, uuid...)
	var nums [16]byte
	binary.BigEndian.PutUint64(nums[0:8], startNanos)
	binary.BigEndian.PutUint64(nums[8:16], durNanos)
	msg = append(msg, nums[:]...)
	msg = append(msg, payload...)
	escaped := escapeRBSP(msg)
	nal := []byte{0x00, 0x00, 0x00, 0x01, 0x06, 0x05, byte(len(msg))}
	nal = append(nal, escaped...)
	nal = append(nal, 0x80)
	return nal
}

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

// buildOverflowID3 emits an ID3 tag whose declared millisecond offset cannot
// be represented in ticks, exercising the cross-module overflow path.
func buildOverflowID3() []byte {
	var body []byte
	frame := make([]byte, 10)
	copy(frame, "TXXX")
	text := "ARCHIVE_TS_MS\x00" + "99999999999999999999"
	binary.BigEndian.PutUint32(frame[4:8], uint32(len(text)+1))
	frame = append(frame, 0)
	frame = append(frame, text...)
	body = append(body, frame...)
	header := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0}
	putSyncsafe(header[6:], len(body))
	return append(header, body...)
}
