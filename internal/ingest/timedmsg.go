package ingest

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"

	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/model"
)

// MetaParseResult is the output of a binary timed-metadata parse.
type MetaParseResult struct {
	Events   []model.Event
	Findings []*diag.Error
	Bad      int
	Track    string
	Type     model.EventType
}

// attachFile stamps the source path on retained findings.
func (r *MetaParseResult) attachFile(file string) {
	for _, f := range r.Findings {
		if f.File == "" {
			f.File = file
		}
	}
}

// First returns the first retained finding, if any.
func (r MetaParseResult) First() *diag.Error {
	if len(r.Findings) == 0 {
		return nil
	}
	return r.Findings[0]
}

// Bounds for a single metadata record, enforced before allocation.
const (
	maxMetaRecordBytes = 8 << 20
	maxMetaEvents      = 1 << 18
	maxID3Frames       = 1 << 12
)

func (r *MetaParseResult) record(err *diag.Error) {
	r.Bad++
	if len(r.Findings) < maxRetainedFindings {
		r.Findings = append(r.Findings, err)
	}
}

func newMetaEvent(track, file, digest string, typ model.EventType, rng clock.Range, text, codec string, off int64) model.Event {
	return model.Event{
		Key:          model.NewKey(digest, track, typ, rng),
		SourceDigest: digest,
		Track:        track,
		Type:         typ,
		Range:        rng,
		Text:         text,
		File:         file,
		Offset:       off,
		Codec:        codec,
	}
}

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

// msToTicks converts a nanosecond-based ISO BMFF time to ticks, guarding
// against negative or overflowing products.
func msToTicks(nanos int64) (clock.Ticks, error) {
	if nanos < 0 {
		return 0, fmt.Errorf("%w: negative time %d", clock.ErrInvalidConversion, nanos)
	}
	return clock.FromRational(nanos, 1_000_000_000)
}

// box is a minimal ISO BMFF box header.
type box struct {
	typ     string
	start   int
	payload int
	end     int
}

// readBox parses a box header at off. It returns ok=false when the header is
// truncated, with needOff the offset where the header ran out.
func readBox(data []byte, off int) (box, bool) {
	if off+8 > len(data) {
		return box{}, false
	}
	size := int(binary.BigEndian.Uint32(data[off : off+4]))
	typ := string(data[off+4 : off+8])
	headerLen := 8
	switch size {
	case 1:
		if off+16 > len(data) {
			return box{}, false
		}
		big := binary.BigEndian.Uint64(data[off+8 : off+16])
		if big > uint64(maxMetaRecordBytes) {
			return box{typ: typ, start: off, payload: off + 16, end: -1}, true
		}
		size = int(big)
		headerLen = 16
	case 0:
		size = len(data) - off
	}
	if size < headerLen {
		return box{typ: typ, start: off, payload: off + headerLen, end: -1}, true
	}
	end := off + size
	if end < off || end > len(data) {
		return box{typ: typ, start: off, payload: off + headerLen, end: -1}, true
	}
	return box{typ: typ, start: off, payload: off + headerLen, end: end}, true
}

// ParseEmsg parses ISO BMFF event message boxes found in data and maps each
// event to a time range on the shared clock. Out-of-bounds presentation or
// duration fields are recoverable findings; malformed box headers stop the
// scan at the first corrupt byte.
func ParseEmsg(data []byte, track, file, digest string, timescale int64) MetaParseResult {
	res := parseEmsg(data, track, digest, timescale)
	res.attachFile(file)
	return res
}

func parseEmsg(data []byte, track, digest string, timescale int64) MetaParseResult {
	res := MetaParseResult{Track: track, Type: model.TypeEmsg}
	if timescale <= 0 {
		res.record(diag.New("emsg.timescale", diag.KindInvalidLength, track, 0, clock.Range{}, false, false,
			fmt.Errorf("invalid timescale %d", timescale)))
		return res
	}
	off := 0
	for off < len(data) {
		b, ok := readBox(data, off)
		if !ok {
			res.record(diag.New("emsg.box", diag.KindTruncated, track, int64(off), clock.Range{}, false, true, nil))
			return res
		}
		if b.end < 0 {
			kind := diag.KindInvalidLength
			if b.typ == "emsg" {
				kind = diag.KindTruncated
			}
			res.record(diag.New("emsg.box", kind, track, int64(b.start), clock.Range{}, false, true, nil))
			return res
		}
		if b.typ != "emsg" {
			off = b.end
			continue
		}
		payload := data[b.payload:b.end]
		ev, err := decodeEmsg(payload, b.start, timescale)
		if err != nil {
			kind := diag.KindOutOfRange
			if errors.Is(err, clock.ErrOverflow) {
				kind = diag.KindOverflow
			}
			res.record(diag.New("emsg", kind, track, int64(b.start), clock.Range{}, false, true, err))
			off = b.end
			continue
		}
		if len(res.Events) >= maxMetaEvents {
			res.record(diag.New("emsg.limit", diag.KindInvalidLength, track, int64(b.start), clock.Range{}, false, false, nil))
			return res
		}
		ev.Key = model.NewKey(digest, track, model.TypeEmsg, ev.Range)
		ev.SourceDigest = digest
		ev.Track = track
		ev.Type = model.TypeEmsg
		// File is stamped by the exported wrapper.
		ev.Offset = int64(b.start)
		res.Events = append(res.Events, ev)
		off = b.end
	}
	return res
}

// emsgPayload holds the decoded v0/v1 event message fields.
type emsgPayload struct {
	schemeID    string
	value       string
	timeScale   uint32
	startNanos  int64
	durNanos    int64
	id          uint32
	messageData []byte
}

func decodeEmsg(payload []byte, absStart int, fallbackTimescale int64) (model.Event, error) {
	// A full box: version/flags (4 bytes).
	if len(payload) < 4 {
		return model.Event{}, fmt.Errorf("emsg payload too short")
	}
	version := payload[0]
	pos := 4
	var p emsgPayload
	if version == 0 {
		// scheme_id_uri, value are NUL-terminated; then timescale u32,
		// presentation_time_delta u32, event_duration u32, id u32.
		var ok bool
		p.schemeID, pos, ok = readCString(payload, pos)
		if !ok {
			return model.Event{}, fmt.Errorf("scheme_id_uri not terminated")
		}
		p.value, pos, ok = readCString(payload, pos)
		if !ok {
			return model.Event{}, fmt.Errorf("value not terminated")
		}
		if pos+16 > len(payload) {
			return model.Event{}, fmt.Errorf("emsg v0 fields truncated")
		}
		p.timeScale = binary.BigEndian.Uint32(payload[pos : pos+4])
		delta := int64(binary.BigEndian.Uint32(payload[pos+4 : pos+8]))
		dur := int64(binary.BigEndian.Uint32(payload[pos+8 : pos+12]))
		p.id = binary.BigEndian.Uint32(payload[pos+12 : pos+16])
		pos += 16
		if p.timeScale == 0 {
			return model.Event{}, fmt.Errorf("emsg timescale zero")
		}
		// Convert ticks in the event timescale to nanoseconds, checking for
		// overflow before multiplying.
		startNanos, err := scaleToNanos(delta, int64(p.timeScale))
		if err != nil {
			return model.Event{}, err
		}
		durNanos, err := scaleToNanos(dur, int64(p.timeScale))
		if err != nil {
			return model.Event{}, err
		}
		p.startNanos, p.durNanos = startNanos, durNanos
	} else if version == 1 {
		if pos+20 > len(payload) {
			return model.Event{}, fmt.Errorf("emsg v1 fields truncated")
		}
		p.timeScale = binary.BigEndian.Uint32(payload[pos : pos+4])
		start := int64(binary.BigEndian.Uint64(payload[pos+4 : pos+12]))
		dur := int64(binary.BigEndian.Uint32(payload[pos+12 : pos+16]))
		p.id = binary.BigEndian.Uint32(payload[pos+16 : pos+20])
		pos += 20
		if p.timeScale == 0 {
			return model.Event{}, fmt.Errorf("emsg timescale zero")
		}
		var ok bool
		p.schemeID, pos, ok = readCString(payload, pos)
		if !ok {
			return model.Event{}, fmt.Errorf("scheme_id_uri not terminated")
		}
		p.value, pos, ok = readCString(payload, pos)
		if !ok {
			return model.Event{}, fmt.Errorf("value not terminated")
		}
		startNanos, err := scaleToNanos(start, int64(p.timeScale))
		if err != nil {
			return model.Event{}, err
		}
		durNanos, err := scaleToNanos(dur, int64(p.timeScale))
		if err != nil {
			return model.Event{}, err
		}
		p.startNanos, p.durNanos = startNanos, durNanos
	} else {
		return model.Event{}, fmt.Errorf("unsupported emsg version %d", version)
	}
	p.messageData = payload[pos:]
	start, err := msToTicks(p.startNanos)
	if err != nil {
		return model.Event{}, err
	}
	dur, err := msToTicks(p.durNanos)
	if err != nil {
		return model.Event{}, err
	}
	end, err := clock.AddChecked(start, dur)
	if err != nil {
		return model.Event{}, err
	}
	text := p.schemeID + "\x00" + p.value
	if len(p.messageData) > 0 {
		text += "\x00" + sanitizeText(p.messageData)
	}
	return model.Event{Range: clock.Range{Start: start, End: end}, Text: text}, nil
}

func readCString(b []byte, pos int) (string, int, bool) {
	if pos < 0 || pos > len(b) {
		return "", pos, false
	}
	i := bytes.IndexByte(b[pos:], 0)
	if i < 0 {
		return "", pos, false
	}
	return string(b[pos : pos+i]), pos + i + 1, true
}

// scaleToNanos converts n units at timescale to nanoseconds with overflow
// detection.
func scaleToNanos(n, timescale int64) (int64, error) {
	if n < 0 || timescale <= 0 {
		return 0, fmt.Errorf("invalid timebase %d/%d", n, timescale)
	}
	hi, lo := bits.Mul64(uint64(n), 1_000_000_000)
	if hi >= uint64(timescale) {
		return 0, clock.ErrOverflow
	}
	q, _ := bits.Div64(hi, lo, uint64(timescale))
	if q > math.MaxInt64 {
		return 0, clock.ErrOverflow
	}
	return int64(q), nil
}

func sanitizeText(b []byte) string {
	// Replace NUL and control bytes so diagnostics and manifests stay
	// single-line and printable.
	out := make([]byte, len(b))
	for i, c := range b {
		if c < 0x20 {
			out[i] = '?'
		} else {
			out[i] = c
		}
	}
	return string(out)
}

// maxNALBytes bounds a single NAL unit before allocation.
const maxNALBytes = 4 << 20

// H.264 and H.265 Annex B start codes.
var (
	startCode3 = []byte{0x00, 0x00, 0x01}
	startCode4 = []byte{0x00, 0x00, 0x00, 0x01}
)

// seiTimecodes carries the archival timing fields decoded from a user-data
// unregistered SEI message.
type seiTimecode struct {
	UUID       string
	StartNanos int64
	DurNanos   int64
	Payload    string
}

// ParseSEI scans an Annex B elementary stream byte blob for SEI NAL units that
// carry a user-data unregistered message with the archivist UUID. It records
// the first byte of a NAL unit whose declared SEI length runs past the NAL.
// Both H.264 (1-byte NAL header) and H.265 (2-byte NAL header) are supported.
func ParseSEI(data []byte, track, file, digest, codec string) MetaParseResult {
	res := parseSEI(data, track, digest, codec)
	res.attachFile(file)
	return res
}

func parseSEI(data []byte, track, digest, codec string) MetaParseResult {
	res := MetaParseResult{Track: track, Type: model.TypeSEI}
	offsets := annexBNALs(data)
	for _, nal := range offsets {
		if nal.end < 0 {
			res.record(diag.New("sei.nal", diag.KindTruncated, track, int64(nal.start), clock.Range{}, false, true, nil))
			continue
		}
		payload := unescapeRBSP(data[nal.payload:nal.end])
		tc, isSEI, err := decodeSEI(payload, codec)
		if err != nil {
			var oe *seiLengthError
			if errors.As(err, &oe) {
				abs := int64(nal.payload + oe.offset)
				res.record(diag.New("sei.length", diag.KindInvalidLength, track, abs, clock.Range{}, false, true, err))
				continue
			}
			if !isSEI {
				// A non-SEI NAL that fails to parse carries no archival
				// metadata and is not a finding.
				continue
			}
			res.record(diag.New("sei.payload", diag.KindCorrupt, track, int64(nal.start), clock.Range{}, false, true, err))
			continue
		}
		if !isSEI {
			continue
		}
		start, err := msToTicks(tc.StartNanos)
		if err != nil {
			kind := diag.KindInvalidLength
			if errors.Is(err, clock.ErrOverflow) {
				kind = diag.KindOverflow
			}
			res.record(diag.New("sei.time", kind, track, int64(nal.start), clock.Range{}, false, true, err))
			continue
		}
		dur, err := msToTicks(tc.DurNanos)
		if err != nil {
			kind := diag.KindInvalidLength
			if errors.Is(err, clock.ErrOverflow) {
				kind = diag.KindOverflow
			}
			res.record(diag.New("sei.time", kind, track, int64(nal.start), clock.Range{}, false, true, err))
			continue
		}
		end, err := clock.AddChecked(start, dur)
		if err != nil {
			res.record(diag.New("sei.time", diag.KindOverflow, track, int64(nal.start), clock.Range{}, false, true, err))
			continue
		}
		if len(res.Events) >= maxMetaEvents {
			res.record(diag.New("sei.limit", diag.KindInvalidLength, track, int64(nal.start), clock.Range{}, false, false, nil))
			return res
		}
		rng := clock.Range{Start: start, End: end}
		text := "uuid=" + tc.UUID
		if tc.Payload != "" {
			text += " payload=" + tc.Payload
		}
		ev := newMetaEvent(track, "", digest, model.TypeSEI, rng, text, codec, int64(nal.start))
		res.Events = append(res.Events, ev)
	}
	return res
}

type nalUnit struct {
	start   int // start code offset
	payload int // first NAL header byte
	end     int // end of NAL, or -1 when truncated
}

func annexBNALs(data []byte) []nalUnit {
	var out []nalUnit
	i := 0
	for i+3 <= len(data) {
		scLen := 0
		if i+4 <= len(data) && bytes.Equal(data[i:i+4], startCode4) {
			scLen = 4
		} else if bytes.Equal(data[i:i+3], startCode3) {
			scLen = 3
		} else {
			i++
			continue
		}

		payload := i + scLen
		next := len(data)
		for j := payload; j+3 <= len(data); j++ {
			if data[j] == 0 && data[j+1] == 0 && data[j+2] == 1 {
				// Consume any extra leading zeros as part of this start code
				// so a four-byte code is not split into 00 + 00 00 01.
				k := j
				for k > payload && data[k-1] == 0 {
					k--
				}
				next = k
				break
			}
		}
		out = append(out, nalUnit{start: i, payload: payload, end: next})
		if next == len(data) {
			break
		}
		i = next
	}
	return out
}

// unescapeRBSP removes emulation prevention bytes (0x03) that follow a
// two-byte zero run so NAL payloads do not contain false start codes.
func unescapeRBSP(b []byte) []byte {
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c == 0x03 {
			zeros = 0
			continue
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

// seiLengthError reports a SEI payload size that runs past the NAL boundary.
type seiLengthError struct {
	offset int
	size   int
	avail  int
}

func (e *seiLengthError) Error() string {
	return fmt.Sprintf("sei message size %d at %d exceeds %d bytes", e.size, e.offset, e.avail)
}

// decodeSEI parses one NAL payload. It returns isSEI=false for non-SEI NAL
// types. Only user-data unregistered (type 5) messages with the archivist UUID
// are decoded; other SEI messages are skipped by their declared length.
func decodeSEI(payload []byte, codec string) (seiTimecode, bool, error) {
	headerLen := 1
	isSEIType := false
	if codec == "h265" {
		if len(payload) < 2 {
			return seiTimecode{}, false, nil
		}
		nalType := (payload[0] >> 1) & 0x3F
		isSEIType = nalType == 39 || nalType == 40
		headerLen = 2
	} else {
		if len(payload) < 1 {
			return seiTimecode{}, false, nil
		}
		nalType := payload[0] & 0x1F
		isSEIType = nalType == 6
	}
	if !isSEIType {
		return seiTimecode{}, false, nil
	}
	body := payload[headerLen:]
	pos := 0
	for pos < len(body) {
		// An rbsp_stop_bit terminates the SEI message list; remaining bytes
		// are zero padding.
		if body[pos] == 0x80 && allZero(body[pos+1:]) {
			break
		}
		payloadType, n, err := readSEIByte(body, pos)
		if err != nil {
			return seiTimecode{}, true, err
		}
		pos += n
		size, n, err := readSEIByte(body, pos)
		if err != nil {
			return seiTimecode{}, true, err
		}
		pos += n
		if size < 0 || pos+size > len(body) {
			return seiTimecode{}, true, &seiLengthError{offset: pos, size: size, avail: len(body) - pos}
		}
		msg := body[pos : pos+size]
		pos += size
		if payloadType != 5 {
			continue
		}
		tc, ok, err := decodeUserDataUnregistered(msg)
		if err != nil {
			return seiTimecode{}, true, err
		}
		if ok {
			return tc, true, nil
		}
	}
	// A valid SEI NAL with no archivist message carries nothing to map.
	return seiTimecode{}, false, nil
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// readSEIByte reads one ff_coded byte with 0xFF continuation, bounding the run
// so a corrupt stream cannot loop forever.
func readSEIByte(b []byte, pos int) (int, int, error) {
	val, n := 0, 0
	for {
		if pos+n >= len(b) {
			return 0, 0, fmt.Errorf("sei header truncated at %d", pos)
		}
		v := int(b[pos+n])
		val += v
		n++
		if v != 0xFF {
			break
		}
		if n > 8 || val > maxNALBytes {
			return 0, 0, fmt.Errorf("sei length runaway at %d", pos)
		}
	}
	return val, n, nil
}

// archiveSEIUUID is the 16-byte user-data identifier for archivist SEI
// messages.
var archiveSEIUUID = []byte{
	0x8f, 0x2a, 0x11, 0x03, 0x9d, 0x4c, 0x4f, 0x2e,
	0xa1, 0x76, 0x3c, 0x5b, 0x00, 0x01, 0x42, 0x37,
}

func decodeUserDataUnregistered(msg []byte) (seiTimecode, bool, error) {
	if len(msg) < 16 {
		return seiTimecode{}, false, nil
	}
	if !bytes.Equal(msg[:16], archiveSEIUUID) {
		return seiTimecode{}, false, nil
	}
	if len(msg) < 32 {
		return seiTimecode{}, true, fmt.Errorf("archivist sei payload truncated")
	}
	start := int64(binary.BigEndian.Uint64(msg[16:24]))
	dur := int64(binary.BigEndian.Uint64(msg[24:32]))
	if start < 0 || dur < 0 {
		return seiTimecode{}, true, fmt.Errorf("negative sei time")
	}
	return seiTimecode{
		UUID:       "8f2a1103-9d4c-4f2e-a176-3c5b00014237",
		StartNanos: start,
		DurNanos:   dur,
		Payload:    sanitizeText(msg[32:]),
	}, true, nil
}
