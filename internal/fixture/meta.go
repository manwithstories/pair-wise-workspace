package fixture

import (
	"encoding/binary"
)

// OversizedBox writes a top-level box whose 64-bit declared size far
// exceeds the bytes present. The scanner must reject it against its size
// ceiling instead of seeking into the void.
func OversizedBox(declared uint64) []byte {
	return largeBox("free", declared, []byte("OVERSIZED"))
}

// EmsgOptions describes one emsg box at the file's top level.
type EmsgOptions struct {
	Scheme    string
	Value     string
	Timescale uint32
	// Presentation is in the box's own timescale (version 1 semantics).
	Presentation uint64
	Duration     uint32
	ID           uint32
	Data         []byte
}

// EmsgBox encodes a version 1 emsg box. Version 1 places the two strings
// after the numeric fields: timescale, presentation_time, event_duration,
// id, scheme_id_uri, value, message_data (ISO/IEC 23009-1).
func EmsgBox(o EmsgOptions) []byte {
	payload := make([]byte, 0, 64)
	payload = append(payload, 1, 0, 0, 0) // version 1, flags 0
	payload = append(payload, u32(o.Timescale)...)
	payload = append(payload, u64(o.Presentation)...)
	payload = append(payload, u32(o.Duration)...)
	payload = append(payload, u32(o.ID)...)
	payload = append(payload, []byte(o.Scheme)...)
	payload = append(payload, 0)
	payload = append(payload, []byte(o.Value)...)
	payload = append(payload, 0)
	payload = append(payload, o.Data...)
	return box("emsg", payload)
}

// SEIAVCC wraps raw SEI NAL payloads into a 4-byte-length-prefixed AVCC
// sample. Each payload is a full SEI RBSP including its trailing 0x80.
func SEIAVCC(payloads ...[]byte) []byte {
	out := make([]byte, 0, 32)
	for _, p := range payloads {
		// NAL header: nal_ref_idc=0, nal_unit_type=6 (SEI).
		nal := append([]byte{0x06}, p...)
		out = append(out, u32(uint32(len(nal)))...)
		out = append(out, nal...)
	}
	return out
}

// UserDataUnregistered builds a SEI user_data_unregistered payload with the
// given 16-byte UUID and message. The trailing RBSP stop byte is included.
func UserDataUnregistered(uuid [16]byte, msg string) []byte {
	out := []byte{5, byte(len(uuid) + len(msg))}
	out = append(out, uuid[:]...)
	out = append(out, []byte(msg)...)
	out = append(out, 0x80)
	return out
}

// ID3Tag builds a minimal ID3v2.4 tag whose body after the 10-byte header
// is the plain-text title, used as the timed metadata description.
func ID3Tag(text string) []byte {
	body := append([]byte(text), 0)
	out := []byte("ID3\x04\x00\x00")
	size := len(body)
	out = append(out, byte(size>>21&0x7f), byte(size>>14&0x7f), byte(size>>7&0x7f), byte(size&0x7f))
	out = append(out, body...)
	return out
}

// ChapterEntry is one chapter marker for ChapterList.
type ChapterEntry struct {
	Start100ns uint64
	Title      string
}

// ChapterList encodes a chpl box using mediascan's compact chapter profile:
// four FullBox bytes, a uint8 count, then (start100ns, len, title) entries.
func ChapterList(entries []ChapterEntry) []byte {
	payload := make([]byte, 5, 5+len(entries)*9)
	payload[0] = 1 // version 1
	payload[4] = byte(len(entries))
	for _, e := range entries {
		var v [8]byte
		binary.BigEndian.PutUint64(v[:], e.Start100ns)
		payload = append(payload, v[:]...)
		payload = append(payload, byte(len(e.Title)))
		payload = append(payload, e.Title...)
	}
	return box("chpl", payload)
}
