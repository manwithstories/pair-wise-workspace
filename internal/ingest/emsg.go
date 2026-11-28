package ingest

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"

	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/model"
)

// nanosToTicks converts a nanosecond-based media time to ticks on the shared
// clock, guarding negative values.
func nanosToTicks(nanos int64) (clock.Ticks, error) {
	if nanos < 0 {
		return 0, fmt.Errorf("%w: negative time %d", clock.ErrInvalidConversion, nanos)
	}
	return clock.FromNanos(nanos)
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
		ev, err := decodeEmsg(payload)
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

func decodeEmsg(payload []byte) (model.Event, error) {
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
	start, err := nanosToTicks(p.startNanos)
	if err != nil {
		return model.Event{}, err
	}
	dur, err := nanosToTicks(p.durNanos)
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
