package parse

import (
	"encoding/binary"

	"mediasync/internal/model"
	"mediasync/internal/timebase"
)

// ID3ParserVersion identifies the ID3 parser in cache keys.
const ID3ParserVersion = "id3/v1"

// ParseID3 parses a timed ID3-tag track:
//
//	header | (idlen:u8, id, pts:uvarint, paylen:u32, payload)*
//
// ID3 events are point events: their tag applies at one presentation time.
func ParseID3(material string, data []byte) ([]model.Event, error) {
	const track = "id3"
	h, pos, err := readHeader(data, [4]byte{'M', 'I', 'D', '3'}, material, track)
	if err != nil {
		return nil, err
	}
	var events []model.Event
	for pos < len(data) {
		origin := int64(pos)
		lb, err := need(data, pos, 1, material, track)
		if err != nil {
			return nil, err
		}
		idLen := int(lb[0])
		pos++
		idb, err := need(data, pos, idLen, material, track)
		if err != nil {
			return nil, err
		}
		tagID := string(idb)
		pos += idLen
		pts, n := uvar(data[pos:])
		if n <= 0 {
			return nil, model.ByteError(model.ErrCodeTruncatedFrame, material, track,
				int64(pos)+1, int64(len(data)), "truncated pts varint")
		}
		pos += n
		plb, err := need(data, pos, 4, material, track)
		if err != nil {
			return nil, err
		}
		payLen := int64(binary.BigEndian.Uint32(plb))
		pos += 4
		if err := model.ValidateRecordLength(material, track, payLen,
			int64(len(data)-pos), int64(pos)); err != nil {
			return nil, err
		}
		payload, err := need(data, pos, int(payLen), material, track)
		if err != nil {
			return nil, err
		}
		pos += int(payLen)
		tick, err := timebase.Scale(int64(pts), h.Timescale)
		if err != nil {
			return nil, model.ByteError(model.ErrCodeOverflow, material, track, -1, origin,
				err.Error())
		}
		// Copy so the event never aliases the source buffer after reuse.
		pay := make([]byte, len(payload))
		copy(pay, payload)
		events = append(events, model.Event{
			Kind:      model.KindID3,
			Track:     track,
			Source:    material,
			StartTick: tick,
			EndTick:   tick,
			Timescale: h.Timescale,
			Text:      tagID,
			Payload:   pay,
			Origin:    model.ByteRange{Offset: origin, Length: int64(pos) - origin},
		})
	}
	return events, nil
}
