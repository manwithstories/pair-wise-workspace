package ingest

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/model"
)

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
		start, err := nanosToTicks(tc.StartNanos)
		if err != nil {
			kind := diag.KindInvalidLength
			if errors.Is(err, clock.ErrOverflow) {
				kind = diag.KindOverflow
			}
			res.record(diag.New("sei.time", kind, track, int64(nal.start), clock.Range{}, false, true, err))
			continue
		}
		dur, err := nanosToTicks(tc.DurNanos)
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
