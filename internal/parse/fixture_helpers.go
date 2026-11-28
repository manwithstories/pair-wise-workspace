package parse

import "encoding/binary"

// EMSGBoxForFixture builds one deterministic emsg box for the fixture
// generator and external tooling, matching ParseEMSG's wire format.
func EMSGBoxForFixture(timescale, pts, duration, id uint32, payload []byte) []byte {
	const fixed = 28
	size := uint32(emsgHeaderSize + fixed + len(payload))
	b := make([]byte, 0, size)
	var u4 [4]byte
	binary.BigEndian.PutUint32(u4[:], size)
	b = append(b, u4[:]...)
	b = append(b, emsgType[:]...)
	b = append(b, emsgScheme[:]...)
	binary.BigEndian.PutUint32(u4[:], 1) // box version
	b = append(b, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], timescale)
	b = append(b, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], pts)
	b = append(b, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], duration)
	b = append(b, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], id)
	b = append(b, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], uint32(len(payload)))
	b = append(b, u4[:]...)
	return append(b, payload...)
}

// SEINALForFixture builds one deterministic, escape-encoded SEI NAL unit.
func SEINALForFixture(payloadType byte, timescale, pts, duration uint32, payload []byte) []byte {
	rbsp := make([]byte, 0, 1+seiFixedSize+len(payload))
	rbsp = append(rbsp, 0x06) // NAL header
	rbsp = append(rbsp, payloadType)
	var u4 [4]byte
	binary.BigEndian.PutUint32(u4[:], timescale)
	rbsp = append(rbsp, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], pts)
	rbsp = append(rbsp, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], duration)
	rbsp = append(rbsp, u4[:]...)
	rbsp = append(rbsp, payload...)
	escaped := addEPB(rbsp)
	out := append([]byte{0, 0, 1}, 0, 0)
	binary.BigEndian.PutUint16(out[3:5], uint16(len(escaped)))
	return append(out, escaped...)
}
