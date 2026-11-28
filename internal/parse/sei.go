package parse

import (
	"encoding/binary"

	"mediasync/internal/model"
	"mediasync/internal/timebase"
)

// SEIParserVersion identifies the SEI parser in cache keys.
const SEIParserVersion = "sei/v1"

const (
	nalHeaderSize = 5 // startCode(3) + nalLen:u16
	seiFixedSize  = 13 // payloadType(u8) + timescale(u32) + pts(u32) + duration(u32)
)

var startCode = [3]byte{0, 0, 1}

// removeEPB validates H.264/H.265 emulation prevention: a 0x03 byte is
// legal only after the 0x00 0x00 prefix, in which case the 0x03 is
// removed. Any other 0x03 is an illegal escape and reports the exact byte
// position in the source stream.
func removeEPB(rbsp []byte, material, track string, base int64) ([]byte, error) {
	out := make([]byte, 0, len(rbsp))
	for i, b := range rbsp {
		// Per H.264 9.2: a 0x03 is an emulation prevention byte only when
		// the two preceding stream bytes are exactly 0x00 0x00. Any other
		// 0x03 is an illegal escape.
		if b == 0x03 && len(out) >= 2 && out[len(out)-1] == 0x00 && out[len(out)-2] == 0x00 {
			continue // legal emulation prevention byte: drop only the 0x03
		}
		if b == 0x03 {
			return nil, model.ByteError(model.ErrCodeInvalidSEI, material, track,
				-1, base+int64(i), "illegal SEI escape byte (missing 00 00 prefix)")
		}
		out = append(out, b)
	}
	return out, nil
}

// ParseSEI parses a stream of length-prefixed SEI NAL units:
//
//	(00 00 01, nalLen:u16, nal[nalLen])*
//
// Each NAL is header byte + RBSP containing
// payloadType(u8) | timescale(u32) | pts(u32) | duration(u32) | payload.
func ParseSEI(material string, data []byte) ([]model.Event, error) {
	const track = "sei"
	pos := 0
	var events []model.Event
	for pos < len(data) {
		origin := int64(pos)
		hb, err := need(data, pos, nalHeaderSize, material, track)
		if err != nil {
			return nil, err
		}
		if [3]byte{hb[0], hb[1], hb[2]} != startCode {
			return nil, model.ByteError(model.ErrCodeBadMagic, material, track,
				-1, origin, "missing NAL start code 00 00 01")
		}
		nalLen := int64(binary.BigEndian.Uint16(hb[3:5]))
		pos += nalHeaderSize
		if err := model.ValidateRecordLength(material, track, nalLen,
			int64(len(data)-pos), origin); err != nil {
			return nil, err
		}
		if nalLen < 1+seiFixedSize {
			return nil, model.ByteError(model.ErrCodeLengthRange, material, track,
				-1, origin, "SEI NAL shorter than fixed payload")
		}
		nal := data[pos : pos+int(nalLen)]
		pos += int(nalLen)
		// The NAL header byte is never part of the RBSP and must not carry
		// emulation-prevention state into the scan.
		rbsp, err := removeEPB(nal[1:], material, track, origin+nalHeaderSize+1)
		if err != nil {
			return nil, err
		}
		if len(rbsp) < seiFixedSize {
			return nil, model.ByteError(model.ErrCodeTruncatedFrame, material, track,
				origin + nalLen, origin + int64(len(rbsp)) + 1,
				"SEI fixed fields truncated after escape removal")
		}
		payloadType := rbsp[0]
		timescale := int64(binary.BigEndian.Uint32(rbsp[1:5]))
		if timescale == 0 {
			return nil, model.ByteError(model.ErrCodeZeroTimescale, material, track,
				-1, origin+nalHeaderSize+2, "SEI timescale is zero")
		}
		pts := int64(binary.BigEndian.Uint32(rbsp[5:9]))
		duration := int64(binary.BigEndian.Uint32(rbsp[9:13]))
		payload := rbsp[seiFixedSize:]
		if int64(len(payload)) > model.MaxMetadataBytes {
			return nil, model.ByteError(model.ErrCodeOversize, material, track,
				-1, origin, "SEI payload exceeds 64 MiB")
		}
		start, end, err := timebase.ScaleRange(pts, duration, timescale)
		if err != nil {
			return nil, model.ByteError(model.ErrCodeOverflow, material, track, -1, origin,
				err.Error())
		}
		pay := make([]byte, len(payload))
		copy(pay, payload)
		events = append(events, model.Event{
			Kind:      model.KindSEI,
			Track:     track,
			Source:    material,
			StartTick: start,
			EndTick:   end,
			Timescale: timescale,
			Text:      seiText(payloadType),
			Payload:   pay,
			Origin:    model.ByteRange{Offset: origin, Length: int64(nalHeaderSize) + nalLen},
		})
	}
	return events, nil
}

// addEPB inserts emulation prevention bytes per H.264 Annex B. It is used
// by the deterministic fixture generator and by tests.
func addEPB(rbsp []byte) []byte {
	out := make([]byte, 0, len(rbsp)+len(rbsp)/16)
	for _, b := range rbsp {
		// H.264 9.2: a data byte 00/01/02 following 00 00 would create a
		// forbidden start/ reserved trigram, so insert 03 before it. A data
		// 03 never needs escaping: on the wire 00 00 03 can only denote the
		// emulation-prevention sequence, and the decoder strips the 03.
		if len(out) >= 2 && out[len(out)-1] == 0x00 && out[len(out)-2] == 0x00 &&
			b <= 0x02 {
			out = append(out, 0x03)
		}
		out = append(out, b)
	}
	return out
}

func seiText(t byte) string {
	const hexd = "0123456789abcdef"
	return "sei-type=0x" + string([]byte{hexd[t>>4], hexd[t&0xf]})
}
