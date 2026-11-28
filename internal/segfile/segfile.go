// Package segfile defines the agreed on-disk container for timed metadata.
//
// A .seg file is a sequence of self-describing frames. Real AV payloads are
// never decoded or re-encoded; frames carry only metadata (WebVTT cues,
// chapter marks, ID3/emsg/SEI timestamps) plus deterministic filler so CRC
// faults have a precise byte offset to point at.
//
// Layout, all integers big-endian:
//
//	magic "MSEG1\n" (7 bytes), then frames, then a 4-byte CRC32 (IEEE)
//	covering every byte from magic through the last frame.
//
// Frame header (16 bytes): tag[4] | payloadLen uint32 | pts int64 (90 kHz
// ticks). FILL payloads begin with an 8-byte LCG seed followed by generated
// bytes, which lets a decoder regenerate expected content and locate the
// exact first corrupted byte after a checksum mismatch.
package segfile

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
)

// Magic prefixes every segment file.
var Magic = []byte{'M', 'S', 'E', 'G', '1', '\n'}

// Frame tags.
const (
	TagVTT  = "VTT " // WebVTT cue payload (UTF-8 text)
	TagCHAP = "CHAP" // chapter mark
	TagID3  = "ID3 " // ID3 timed metadata
	TagEMSG = "EMSG" // DASH emsg event
	TagSEI  = "SEI " // H.264/HEVC SEI message timestamp
	TagFILL = "FILL" // deterministic filler, no semantic content
)

// FrameHeaderLen is tag(4) + payloadLen(4) + pts(8).
const FrameHeaderLen = 16

// Frame is one timed metadata record inside a segment.
type Frame struct {
	Tag     string
	PTS     int64 // shared 90 kHz ticks, already unwrapped
	Payload []byte
	// Offset is the byte position of the frame header inside the file.
	Offset int64
}

// ErrTruncated marks a file ending in the middle of a frame.
var ErrTruncated = errors.New("segfile: truncated frame")

// TruncationError wraps ErrTruncated and carries the exact byte offset of
// the incomplete frame.
type TruncationError struct {
	Offset int64
}

func (e *TruncationError) Error() string {
	return fmt.Sprintf("%v: incomplete frame at byte %d", ErrTruncated, e.Offset)
}

// Unwrap makes errors.Is(err, ErrTruncated) match a TruncationError.
func (e *TruncationError) Unwrap() error { return ErrTruncated }

// CRCError reports a payload checksum mismatch. When Expected is non-nil the
// decoder regenerated the content and Offset points at the exact first byte
// that differs; otherwise Offset points at the start of the suspect payload.
type CRCError struct {
	Offset   int64
	Expected []byte // regenerated full file bytes, nil when not regenerable
	Want     uint32
	Got      uint32
}

func (e *CRCError) Error() string {
	return fmt.Sprintf("segfile: crc mismatch, first bad byte at offset %d", e.Offset)
} // Encode serialises frames and appends the whole-file checksum.
func Encode(frames []Frame) ([]byte, error) {
	size := len(Magic)
	for _, f := range frames {
		if len(f.Tag) != 4 {
			return nil, fmt.Errorf("segfile: tag %q must be 4 bytes", f.Tag)
		}
		size += FrameHeaderLen + len(f.Payload)
	}
	buf := make([]byte, 0, size+4)
	buf = append(buf, Magic...)
	for _, f := range frames {
		buf = append(buf, f.Tag...)
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(f.Payload)))
		buf = append(buf, l[:]...)
		var p [8]byte
		binary.BigEndian.PutUint64(p[:], uint64(f.PTS))
		buf = append(buf, p[:]...)
		buf = append(buf, f.Payload...)
	}
	var sum [4]byte
	binary.BigEndian.PutUint32(sum[:], crc32.ChecksumIEEE(buf))
	buf = append(buf, sum[:]...)
	return buf, nil
}

// Decode parses a segment. On CRC mismatch it returns the complete frame list
// together with a *CRCError whose Offset is the exact first diverging byte
// whenever filler content can be regenerated. Truncation returns frames read
// so far and an error wrapping ErrTruncated with the incomplete frame's
// offset.
func Decode(data []byte) ([]Frame, error) {
	if len(data) < len(Magic)+4 {
		return nil, &TruncationError{Offset: int64(len(data))}
	}
	if string(data[:len(Magic)]) != string(Magic) {
		return nil, errors.New("segfile: bad magic")
	}
	body := data[:len(data)-4]
	want := binary.BigEndian.Uint32(data[len(data)-4:])
	got := crc32.ChecksumIEEE(body)

	frames, err := scanFrames(body)
	if err != nil {
		return frames, err
	}
	if want == got {
		return frames, nil
	}
	off, expected := locateCorruption(body, frames)
	return frames, &CRCError{Offset: off, Expected: expected, Want: want, Got: got}
}

func scanFrames(body []byte) ([]Frame, error) {
	var frames []Frame
	pos := len(Magic)
	for pos < len(body) {
		frameStart := pos
		if pos+FrameHeaderLen > len(body) {
			return frames, &TruncationError{Offset: int64(frameStart)}
		}
		tag := string(body[pos : pos+4])
		plen := int(binary.BigEndian.Uint32(body[pos+4 : pos+8]))
		pts := int64(binary.BigEndian.Uint64(body[pos+8 : pos+16]))
		payStart := pos + FrameHeaderLen
		payEnd := payStart + plen
		if payEnd > len(body) {
			return frames, &TruncationError{Offset: int64(frameStart)}
		}
		payload := make([]byte, plen)
		copy(payload, body[payStart:payEnd])
		frames = append(frames, Frame{
			Tag: tag, PTS: pts, Payload: payload, Offset: int64(frameStart),
		})
		pos = payEnd
	}
	return frames, nil
}

// locateCorruption rebuilds the expected file from deterministic FILL frames
// and returns the first differing byte. Non-filler frames cannot be
// regenerated; for those the payload start offset is reported.
func locateCorruption(body []byte, frames []Frame) (int64, []byte) {
	expected := make([]byte, 0, len(body))
	expected = append(expected, Magic...)
	for _, f := range frames {
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(f.Payload)))
		var p [8]byte
		binary.BigEndian.PutUint64(p[:], uint64(f.PTS))
		expected = append(expected, f.Tag...)
		expected = append(expected, l[:]...)
		expected = append(expected, p[:]...)
		if f.Tag == TagFILL && len(f.Payload) >= 8 {
			expected = append(expected, RegenFiller(f.Payload)...)
		} else {
			expected = append(expected, f.Payload...)
		}
	}
	n := len(expected)
	if n > len(body) {
		n = len(body)
	}
	for i := 0; i < n; i++ {
		if expected[i] != body[i] {
			return int64(i), expected
		}
	}
	return int64(n), expected
}

// LCG constants from Numerical Recipes, used only for reproducible filler.
const (
	lcgMul  = 1103515245
	lcgInc  = 12345
	lcgMask = 0x7fffffff
)

// MakeFiller builds a filler payload: 8-byte big-endian seed then generated
// bytes derived solely from that seed.
func MakeFiller(seed uint64, n int) []byte {
	buf := make([]byte, 8+n)
	binary.BigEndian.PutUint64(buf[:8], seed)
	state := int64(seed)
	for i := 0; i < n; i++ {
		state = (state*lcgMul + lcgInc) & lcgMask
		buf[8+i] = byte(state >> 16)
	}
	return buf
}

// RegenFiller reconstructs the expected payload from an observed one's seed.
func RegenFiller(payload []byte) []byte {
	if len(payload) < 8 {
		return append([]byte(nil), payload...)
	}
	return MakeFiller(binary.BigEndian.Uint64(payload[:8]), len(payload)-8)
}
