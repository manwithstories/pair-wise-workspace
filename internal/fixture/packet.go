package fixture

// makePacket builds one 188-byte MPEG-TS packet carrying a PES frame.
//
// PID 0x0010, payload-only, continuity counter supplied by the caller. The PES
// header holds a 33-bit PTS and the ES body starts with an AUD NAL followed by
// either an IDR (0x65) or non-IDR (0x61) slice NAL.
func makePacket(cc byte, pts int64, keyframe bool) []byte {
	pkt := make([]byte, 188)
	pkt[0] = 0x47 // sync byte
	pkt[1] = 0x40 // payload-unit-start indicator, PID high bits = 0
	pkt[2] = 0x10 // PID low 8 bits -> PID 0x0010
	pkt[3] = 0x10 | (cc & 0x0F)

	payload := pkt[4:]
	pos := 0
	// PES packet header: start code, stream id 0xE0, length, flags, header len.
	payload[pos] = 0x00
	pos++
	payload[pos] = 0x00
	pos++
	payload[pos] = 0x01
	pos++
	payload[pos] = 0xE0
	pos++
	payload[pos] = 0x00 // PES packet length high
	pos++
	payload[pos] = 0x00 // PES packet length low
	pos++
	payload[pos] = 0x80 // marker bits + PTS-only flag
	pos++
	payload[pos] = 0x80 // PTS DTS flags = 10 (PTS only)
	pos++
	payload[pos] = 0x05 // header data length = 5
	pos++
	pos += encodePTS(payload[pos:pos+5], pts)

	// ES: AUD NAL then slice NAL.
	payload[pos] = 0x00
	pos++
	payload[pos] = 0x00
	pos++
	payload[pos] = 0x01
	pos++
	payload[pos] = 0x09 // access-unit delimiter
	pos++
	payload[pos] = 0x00
	pos++
	payload[pos] = 0x00
	pos++
	payload[pos] = 0x01
	pos++
	if keyframe {
		payload[pos] = 0x65 // IDR slice
	} else {
		payload[pos] = 0x61 // non-IDR slice
	}
	// Remaining payload bytes stay zero (stuffing), which is legal TS padding.
	return pkt
}

// encodePTS writes the 33-bit PTS into the standard 5-byte marker layout.
func encodePTS(b []byte, pts int64) int {
	b[0] = 0x21 | byte((pts>>29)&0x0E)
	b[1] = byte(pts >> 22)
	b[2] = byte(pts>>14) | 0x01
	b[3] = byte(pts >> 7)
	b[4] = byte(pts<<1) | 0x01
	return 5
}
