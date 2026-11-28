package parse

import (
	"encoding/binary"

	"mediasync/internal/model"
	"mediasync/internal/timebase"
)

// EMSGParserVersion identifies the emsg parser in cache keys.
const EMSGParserVersion = "emsg/v1"

const emsgHeaderSize = 8 // size:u32 + type:u32

// emsg box payload layout (all big-endian), matching ISO/IEC 23009-1
// version 0 boxes:
//
//	scheme(4) | version(4) | timescale(u32) | ptsDelta(u32) |
//	duration(u32) | id(u32) | payloadLen(u32) | payload
var emsgType = [4]byte{'e', 'm', 's', 'g'}
var emsgScheme = [4]byte{'u', 'r', 'n', ':'}

// ParseEMSG parses a concatenation of emsg boxes.
func ParseEMSG(material string, data []byte) ([]model.Event, error) {
	const track = "emsg"
	pos := 0
	var events []model.Event
	for pos < len(data) {
		origin := int64(pos)
		hb, err := need(data, pos, emsgHeaderSize, material, track)
		if err != nil {
			return nil, err
		}
		boxSize := int64(binary.BigEndian.Uint32(hb[:4]))
		boxType := [4]byte{hb[4], hb[5], hb[6], hb[7]}
		if boxType != emsgType {
			return nil, model.ByteError(model.ErrCodeBadMagic, material, track,
				-1, origin+4, "box is not an emsg box")
		}
		// The declared box must fit inside the file. When it does not, the
		// first missing byte is exactly the current file length (or the
		// declared end, when the cursor already overran).
		if boxSize < int64(emsgHeaderSize) {
			return nil, model.ByteError(model.ErrCodeLengthRange, material, track,
				-1, origin, "emsg box smaller than header")
		}
		if err := model.ValidateRecordLength(material, track, boxSize,
			int64(len(data)-pos), origin); err != nil {
			return nil, err
		}
		pb, err := need(data, pos+emsgHeaderSize, int(boxSize-emsgHeaderSize), material, track)
		if err != nil {
			return nil, err
		}
		const fixed = 28 // scheme..payloadLen fields
		if int64(len(pb)) < fixed {
			return nil, model.ByteError(model.ErrCodeTruncatedFrame, material, track,
				origin + boxSize, origin + int64(len(pb)) + int64(emsgHeaderSize),
				"emsg fixed header truncated")
		}
		if [4]byte{pb[0], pb[1], pb[2], pb[3]} != emsgScheme {
			return nil, model.ByteError(model.ErrCodeBadMagic, material, track,
				-1, origin+emsgHeaderSize, "unknown emsg scheme")
		}
		timescale := int64(binary.BigEndian.Uint32(pb[8:12]))
		if timescale == 0 {
			return nil, model.ByteError(model.ErrCodeZeroTimescale, material, track,
				-1, origin+emsgHeaderSize+8, "emsg timescale is zero")
		}
		ptsDelta := int64(binary.BigEndian.Uint32(pb[12:16]))
		duration := int64(binary.BigEndian.Uint32(pb[16:20]))
		id := binary.BigEndian.Uint32(pb[20:24])
		payLen := int64(binary.BigEndian.Uint32(pb[24:28]))
		avail := int64(len(pb)) - fixed
		if payLen > avail {
			return nil, model.ByteError(model.ErrCodeTruncatedFrame, material, track,
				origin + boxSize, origin + emsgHeaderSize + fixed + avail,
				"emsg payload truncated")
		}
		if err := model.ValidateRecordLength(material, track, payLen, avail,
			origin+emsgHeaderSize+fixed); err != nil {
			return nil, err
		}
		payload := pb[fixed : fixed+payLen]
		start, end, err := timebase.ScaleRange(ptsDelta, duration, timescale)
		if err != nil {
			return nil, model.ByteError(model.ErrCodeOverflow, material, track, -1, origin,
				err.Error())
		}
		pay := make([]byte, len(payload))
		copy(pay, payload)
		events = append(events, model.Event{
			Kind:      model.KindEMSG,
			Track:     track,
			Source:    material,
			StartTick: start,
			EndTick:   end,
			Timescale: timescale,
			Text:      emsgText(id),
			Payload:   pay,
			Origin:    model.ByteRange{Offset: origin, Length: boxSize},
		})
		pos += int(boxSize)
	}
	return events, nil
}

func emsgText(id uint32) string {
	const hexd = "0123456789abcdef"
	out := make([]byte, 10)
	copy(out, "emsg-id=0x")
	for i := 0; i < 8; i++ {
		out[2+i] = hexd[(id>>uint(28-4*i))&0xf]
	}
	return string(out)
}
