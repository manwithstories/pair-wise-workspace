// Package parse contains the per-track wire-format parsers. Every parser
// consumes one whole source file, emits model.Event values on the internal
// 90 kHz grid, and reports faults with the precise material, track, error
// code and first bad byte. No parser ever allocates a record before its
// declared length has been validated.
//
// The on-disk formats are deterministic container formats defined by this
// project (see the fixture generator); they do not require external media.
package parse

import (
	"encoding/binary"
	"math"

	"mediasync/internal/model"
	"mediasync/internal/timebase"
)

// Parser versions participate in cache identity. Bump a constant whenever
// the corresponding parser's output semantics change.
const (
	SubtitleParserVersion = "sub/v1"
	ChapterParserVersion  = "ch/v1"
)

const headerSize = 9 // magic(4) + version(1) + timescale(4)

// Header is the common envelope of every track file.
type Header struct {
	Magic     [4]byte
	Version   byte
	Timescale int64
}

func readHeader(data []byte, want [4]byte, material, track string) (Header, int, error) {
	if len(data) < headerSize {
		return Header{}, 0, model.ByteError(model.ErrCodeTruncatedFrame, material, track,
			int64(headerSize), int64(len(data)), "file shorter than header")
	}
	var h Header
	copy(h.Magic[:], data[:4])
	if h.Magic != want {
		return Header{}, 0, model.ByteError(model.ErrCodeBadMagic, material, track,
			-1, 0, "unexpected track magic")
	}
	h.Version = data[4]
	h.Timescale = int64(binary.BigEndian.Uint32(data[5:9]))
	if h.Timescale == 0 {
		return Header{}, 0, model.ByteError(model.ErrCodeZeroTimescale, material, track,
			-1, 5, "timescale is zero")
	}
	return h, headerSize, nil
}

// need returns data[pos:pos+n] or a truncation error whose bad byte is the
// first byte that the file does not contain.
func need(data []byte, pos, n int, material, track string) ([]byte, error) {
	if n < 0 || pos < 0 {
		return nil, model.ByteError(model.ErrCodeLengthRange, material, track, -1, int64(pos),
			"internal length error")
	}
	if pos+n > len(data) || pos+n < pos {
		expected := int64(pos + n)
		bad := int64(len(data))
		if pos > len(data) {
			bad = int64(pos)
		}
		return nil, model.ByteError(model.ErrCodeTruncatedFrame, material, track, expected, bad,
			"frame truncated")
	}
	return data[pos : pos+n], nil
}

func uvar(data []byte) (uint64, int) {
	v, n := binary.Uvarint(data)
	return v, n
}

// ParseSubtitle parses a subtitle track:
//
//	header | (start:uvarint, duration:uvarint, textlen:u32, text)*
//
// A zero-duration subtitle is an input error.
func ParseSubtitle(material string, data []byte) ([]model.Event, error) {
	const track = "subtitle"
	h, pos, err := readHeader(data, [4]byte{'M', 'S', 'U', 'B'}, material, track)
	if err != nil {
		return nil, err
	}
	var events []model.Event
	for pos < len(data) {
		origin := int64(pos)
		start, n := uvar(data[pos:])
		if n <= 0 {
			return nil, model.ByteError(model.ErrCodeTruncatedFrame, material, track,
				int64(pos)+1, int64(len(data)), "truncated start varint")
		}
		pos += n
		dur, n := uvar(data[pos:])
		if n <= 0 {
			return nil, model.ByteError(model.ErrCodeTruncatedFrame, material, track,
				int64(pos)+1, int64(len(data)), "truncated duration varint")
		}
		pos += n
		lb, err := need(data, pos, 4, material, track)
		if err != nil {
			return nil, err
		}
		textLen := int64(binary.BigEndian.Uint32(lb))
		pos += 4
		if err := model.ValidateRecordLength(material, track, textLen,
			int64(len(data)-pos), int64(pos)); err != nil {
			return nil, err
		}
		tb, err := need(data, pos, int(textLen), material, track)
		if err != nil {
			return nil, err
		}
		text := string(tb)
		pos += int(textLen)
		if dur == 0 {
			return nil, model.ByteError(model.ErrCodeZeroDuration, material, track,
				-1, origin, "subtitle has zero duration")
		}
		if start > math.MaxInt64 || dur > math.MaxInt64 || start+dur < start {
			return nil, model.ByteError(model.ErrCodeOverflow, material, track, -1, origin,
				"timestamp overflow")
		}
		s, e, err := timebase.ScaleRange(int64(start), int64(dur), h.Timescale)
		if err != nil {
			return nil, model.ByteError(model.ErrCodeOverflow, material, track, -1, origin,
				err.Error())
		}
		ev := model.Event{
			Kind:      model.KindSubtitle,
			Track:     track,
			Source:    material,
			StartTick: s,
			EndTick:   e,
			Timescale: h.Timescale,
			Text:      text,
			Origin:    model.ByteRange{Offset: origin, Length: int64(pos) - origin},
		}
		if err := ev.Validate(); err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	return events, nil
}

// ParseChapter parses a chapter track:
//
//	header | (start:uvarint, titlelen:u32, title)*
//
// Chapters are point events (zero-length intervals are legal here).
func ParseChapter(material string, data []byte) ([]model.Event, error) {
	const track = "chapter"
	h, pos, err := readHeader(data, [4]byte{'M', 'C', 'H', 'P'}, material, track)
	if err != nil {
		return nil, err
	}
	var events []model.Event
	for pos < len(data) {
		origin := int64(pos)
		start, n := uvar(data[pos:])
		if n <= 0 {
			return nil, model.ByteError(model.ErrCodeTruncatedFrame, material, track,
				int64(pos)+1, int64(len(data)), "truncated start varint")
		}
		pos += n
		lb, err := need(data, pos, 4, material, track)
		if err != nil {
			return nil, err
		}
		titleLen := int64(binary.BigEndian.Uint32(lb))
		pos += 4
		if err := model.ValidateRecordLength(material, track, titleLen,
			int64(len(data)-pos), int64(pos)); err != nil {
			return nil, err
		}
		tb, err := need(data, pos, int(titleLen), material, track)
		if err != nil {
			return nil, err
		}
		pos += int(titleLen)
		tick, err := timebase.Scale(int64(start), h.Timescale)
		if err != nil {
			return nil, model.ByteError(model.ErrCodeOverflow, material, track, -1, origin,
				err.Error())
		}
		events = append(events, model.Event{
			Kind:      model.KindChapter,
			Track:     track,
			Source:    material,
			StartTick: tick,
			EndTick:   tick,
			Timescale: h.Timescale,
			Text:      string(tb),
			Origin:    model.ByteRange{Offset: origin, Length: int64(pos) - origin},
		})
	}
	return events, nil
}
