package ingest

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/model"
)

// ID3 v2 header layout.
const (
	id3HeaderLen = 10
	id3FooterLen = 10
)

// id3Frame is one decoded text frame from an ID3 tag.
type id3Frame struct {
	ID   string
	Text string
}

// ParseID3 parses an ID3v2 tag. The tag carries no timestamp of its own in the
// archived fixtures; the first TXXX:ARCHIVE_TS / COMM frame supplies a
// millisecond offset, otherwise the record is placed at startTick. One tag
// yields at most one event keyed by its time range.
func ParseID3(data []byte, track, file, digest string, startTick clock.Ticks) MetaParseResult {
	res := parseID3(data, track, digest, startTick)
	res.attachFile(file)
	return res
}

func parseID3(data []byte, track, digest string, startTick clock.Ticks) MetaParseResult {
	res := MetaParseResult{Track: track, Type: model.TypeID3}
	if len(data) == 0 {
		res.record(diag.New("id3.header", diag.KindTruncated, track, 0, clock.Range{}, false, true, nil))
		return res
	}
	if len(data) < id3HeaderLen {
		res.record(diag.New("id3.header", diag.KindTruncated, track, 0, clock.Range{}, false, true, nil))
		return res
	}
	off := 0
	for off < len(data) {
		if len(data)-off < id3HeaderLen {
			res.record(diag.New("id3.header", diag.KindTruncated, track, int64(off), clock.Range{}, false, true, nil))
			break
		}
		h := data[off : off+id3HeaderLen]
		if !bytes.Equal(h[:3], []byte("ID3")) {
			res.record(diag.New("id3.header", diag.KindCorrupt, track, int64(off), clock.Range{}, false, true, nil))
			break
		}
		version := h[3]
		if version < 2 || version > 4 {
			res.record(diag.New("id3.header", diag.KindCorrupt, track, int64(off), clock.Range{}, false, true, nil))
			break
		}
		sizeBytes := h[6:10]
		size, ok := syncsafeToInt(sizeBytes)
		if !ok {
			res.record(diag.New("id3.size", diag.KindInvalidLength, track, int64(off+6), clock.Range{}, false, true, nil))
			break
		}
		if size > maxMetaRecordBytes {
			res.record(diag.New("id3.size", diag.KindInvalidLength, track, int64(off+6), clock.Range{}, false, true, nil))
			break
		}
		bodyLen := size
		if version == 4 && h[5]&0x10 != 0 {
			bodyLen += id3FooterLen
		}
		tagEnd := off + id3HeaderLen + bodyLen
		if tagEnd > len(data) {
			res.record(diag.New("id3.truncated", diag.KindTruncated, track, int64(off), clock.Range{}, false, true, nil))
			break
		}
		body := data[off+id3HeaderLen : off+id3HeaderLen+size]
		base := int64(off)
		frames, err := decodeID3Frames(body, version)
		if err != nil {
			res.record(diag.New("id3.frames", diag.KindCorrupt, track, base, clock.Range{}, false, true, err))
			off = tagEnd
			continue
		}
		rng, terr := id3Range(frames, startTick)
		if terr != nil {
			kind := diag.KindCorrupt
			if errors.Is(terr, clock.ErrOverflow) {
				kind = diag.KindOverflow
			}
			res.record(diag.New("id3.timing", kind, track, base, clock.Range{}, false, true, terr))
			off = tagEnd
			continue
		}
		if len(res.Events) >= maxMetaEvents {
			res.record(diag.New("id3.limit", diag.KindInvalidLength, track, base, rng, true, false, nil))
			return res
		}
		res.Events = append(res.Events, newMetaEvent(track, "", digest, model.TypeID3, rng, renderID3Text(frames), "", base))
		off = tagEnd
	}
	return res
}

func id3Range(frames []id3Frame, startTick clock.Ticks) (clock.Range, error) {
	var start clock.Ticks = startTick
	var duration clock.Ticks
	for _, f := range frames {
		if f.ID != "TXXX" && f.ID != "COMM" {
			continue
		}
		key, value, ok := strings.Cut(f.Text, "\x00")
		if !ok {
			continue
		}
		switch strings.ToUpper(key) {
		case "ARCHIVE_TS_MS":
			ms, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				cause := clock.ErrInvalidConversion
				if errors.Is(err, strconv.ErrRange) {
					cause = clock.ErrOverflow
				}
				return clock.Range{}, fmt.Errorf("start timestamp %q: %w", value, cause)
			}
			t, err := clock.FromMillis(ms)
			if err != nil {
				return clock.Range{}, err
			}
			start = t
		case "ARCHIVE_DUR_MS":
			ms, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				cause := clock.ErrInvalidConversion
				if errors.Is(err, strconv.ErrRange) {
					cause = clock.ErrOverflow
				}
				return clock.Range{}, fmt.Errorf("duration %q: %w", value, cause)
			}
			t, err := clock.FromMillis(ms)
			if err != nil {
				return clock.Range{}, err
			}
			duration = t
		}
	}
	end, err := clock.AddChecked(start, duration)
	if err != nil {
		return clock.Range{}, err
	}
	return clock.Range{Start: start, End: end}, nil
}

func renderID3Text(frames []id3Frame) string {
	var b strings.Builder
	for i, f := range frames {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(f.ID)
		b.WriteByte(':')
		b.WriteString(f.Text)
	}
	return b.String()
}

// decodeID3Frames decodes text frames from a tag body. Frames are validated
// against the declared tag size; malformed frames abort the whole tag with the
// first bad offset relative to the body.
func decodeID3Frames(body []byte, version byte) ([]id3Frame, error) {
	if len(body) > 0 && body[0]&0x80 != 0 {
		// Unsynchronisation scheme changes byte alignment; reject rather than
		// guess at offsets.
		return nil, fmt.Errorf("unsynchronised tag not supported")
	}
	pos := 0
	var frames []id3Frame
	headerLen := 10
	if version == 2 {
		headerLen = 6
	}
	for pos+headerLen <= len(body) {
		if len(frames) >= maxID3Frames {
			return frames, nil
		}
		var id string
		if version == 2 {
			id = string(body[pos : pos+3])
		} else {
			id = string(body[pos : pos+4])
		}
		if id[0] == 0 {
			break // padding
		}
		var size int
		if version == 2 {
			size = int(body[pos+3])<<16 | int(body[pos+4])<<8 | int(body[pos+5])
		} else if version == 4 {
			v, ok := syncsafeToInt(body[pos+4 : pos+8])
			if !ok {
				return nil, fmt.Errorf("frame %q invalid size at %d", id, pos)
			}
			size = v
		} else {
			size = int(binary.BigEndian.Uint32(body[pos+4 : pos+8]))
		}
		if size < 0 || size > maxMetaRecordBytes {
			return nil, fmt.Errorf("frame %q size %d at %d", id, size, pos)
		}
		dataStart := pos + headerLen
		dataEnd := dataStart + size
		if dataEnd > len(body) {
			return nil, fmt.Errorf("frame %q truncated at %d", id, pos)
		}
		payload := body[dataStart:dataEnd]
		pos = dataEnd
		if len(payload) == 0 {
			continue
		}
		switch {
		case strings.HasPrefix(id, "T"):
			text, err := decodeID3Text(payload)
			if err != nil {
				return nil, fmt.Errorf("frame %q: %w", id, err)
			}
			frames = append(frames, id3Frame{ID: id, Text: text})
		case strings.HasPrefix(id, "COMM") && version >= 3:
			// encoding, language(3), short description NUL, text
			if len(payload) < 4 {
				return nil, fmt.Errorf("frame %q too short at %d", id, pos)
			}
			text, err := decodeCOMM(payload)
			if err != nil {
				return nil, fmt.Errorf("frame %q: %w", id, err)
			}
			frames = append(frames, id3Frame{ID: "COMM", Text: text})
		}
	}
	return frames, nil
}

func syncsafeToInt(b []byte) (int, bool) {
	if len(b) != 4 {
		return 0, false
	}
	for _, v := range b {
		if v&0x80 != 0 {
			return 0, false
		}
	}
	return int(b[0])<<21 | int(b[1])<<14 | int(b[2])<<7 | int(b[3]), true
}

func decodeID3Text(payload []byte) (string, error) {
	if len(payload) < 1 {
		return "", fmt.Errorf("empty text frame")
	}
	return decodeEncoding(payload[0], payload[1:])
}

func decodeCOMM(payload []byte) (string, error) {
	enc := payload[0]
	if len(payload) < 4 {
		return "", fmt.Errorf("short comment")
	}
	rest := payload[4:]
	// description NUL-terminated under the frame encoding, then text.
	descEnd, err := terminator(enc, rest)
	if err != nil {
		return "", err
	}
	desc := rest[:descEnd]
	text, err := decodeEncoding(enc, rest[descEnd+terminatorLen(enc):])
	if err != nil {
		return "", err
	}
	return string(desc) + "\x00" + text, nil
}

func terminatorLen(enc byte) int {
	if enc == 1 || enc == 2 {
		return 2
	}
	return 1
}

func terminator(enc byte, b []byte) (int, error) {
	if enc == 1 || enc == 2 {
		for i := 0; i+1 < len(b); i += 2 {
			if b[i] == 0 && b[i+1] == 0 {
				return i, nil
			}
		}
		return 0, fmt.Errorf("missing terminator")
	}
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return i, nil
	}
	return 0, fmt.Errorf("missing terminator")
}

func decodeEncoding(enc byte, b []byte) (string, error) {
	switch enc {
	case 0, 3:
		return string(bytes.TrimRight(bytes.Trim(b, "\x00"), "\x00")), nil
	case 1, 2:
		// UTF-16 handling: strip BOM and decode naive wide chars; archival
		// fixtures use ASCII, so reject non-ASCII instead of guessing.
		b = bytes.TrimRight(b, "\x00")
		if len(b)%2 != 0 {
			return "", fmt.Errorf("odd UTF-16 payload")
		}
		var sb strings.Builder
		for i := 0; i < len(b); i += 2 {
			if b[i] != 0 {
				return "", fmt.Errorf("non-ASCII UTF-16 payload unsupported")
			}
			sb.WriteByte(b[i+1])
		}
		return sb.String(), nil
	default:
		return "", fmt.Errorf("unknown text encoding %d", enc)
	}
}
