package fixture

import (
	"encoding/binary"
	"os"

	"mediad/internal/mpx"
)

// writeDamagedSource first writes a well-formed camera source and then
// applies four byte-level defects, each at a known offset:
//
//  1. illegal timestamp: one audio packet's pts is moved backwards (the
//     matching index record is updated in tandem, so the monotonicity
//     check in probe — not the CRC check — must classify it);
//  2. corrupt packet: payload bytes are flipped so the packet CRC fails;
//  3. index gap: the last index record's checksum is corrupted, so the
//     probe discards that record and reports an unmatched on-disk packet;
//  4. truncated packet: the file is cut inside the final packet.
//
// Every defect location is derived from the header/index layout, so the
// scanner is expected to locate each one within a single packet.
func writeDamagedSource(path string, seed int64) error {
	tmp := path + ".tmp"
	if err := writeCamSource(tmp, seed, 48000, 2, 5.0, 48000, true); err != nil {
		return err
	}
	h, err := mpx.ReadHeader(tmp)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)

	streamBlock := 4 + 2 + 2 + 4 + len(h.Streams)*28
	indexStart := int64(streamBlock) + 4 // skip indexCount field
	const indexRecordLen = 25

	var audioEntries []mpx.IndexEntry
	var audioIdx []int
	for i, e := range h.Index {
		if e.Stream == 1 {
			audioEntries = append(audioEntries, e)
			audioIdx = append(audioIdx, i)
		}
	}
	if len(audioEntries) < 6 {
		return os.ErrInvalid
	}

	// 1. Illegal timestamp on the 3rd audio packet, index pts kept in sync.
	// Move the pts before the previous packet's pts so monotonicity fails.
	// The packet CRC is recomputed so the packet stays structurally valid:
	// probe must classify this via monotonicity, not via CRC.
	tsPkt := audioEntries[2]
	tsPos := audioIdx[2]
	prevPts := audioEntries[1].Pts
	newPts := prevPts - 1
	tsOff := int64(tsPkt.Offset) + 8 // pts field inside the packet header
	binary.BigEndian.PutUint64(b[tsOff:tsOff+8], newPts)
	idxPtsOff := indexStart + int64(tsPos)*indexRecordLen + 9 // u8 stream + u64 offset
	binary.BigEndian.PutUint64(b[idxPtsOff:idxPtsOff+8], newPts)
	bodyEnd := int64(tsPkt.Offset) + 20 + int64(tsPkt.Size)
	freshCRC := mpx.CRC32(b[int64(tsPkt.Offset):bodyEnd])
	binary.BigEndian.PutUint32(b[bodyEnd:bodyEnd+4], freshCRC)
	// Keep the index record's stored CRC consistent with the rewritten
	// packet so the index still matches; only monotonicity then fails.
	idxCRCOff := indexStart + int64(tsPos)*indexRecordLen + 21 // 1+8+8+4
	binary.BigEndian.PutUint32(b[idxCRCOff:idxCRCOff+4], freshCRC)

	// 2. Corrupt payload: flip four bytes in the 6th audio packet.
	corrupt := audioEntries[5]
	corOff := int64(corrupt.Offset) + 20 // payload begins after the header
	for i := 0; i < 4; i++ {
		b[corOff+int64(i)] ^= 0xFF
	}

	// 3. Index gap: corrupt the CRC of a middle audio index record. The
	// packet itself stays intact, so probe keeps the packet but reports
	// that its index record is unreliable (a distinct, non-truncated gap).
	gapIdx := audioIdx[8]
	crcOff := indexStart + int64(gapIdx)*indexRecordLen + 21 // 1+8+8+4
	b[crcOff] ^= 0xFF

	// 4. Truncation: cut 20 bytes off the end, inside the last packet.
	truncated := b[:len(b)-20]

	return os.WriteFile(path, truncated, 0o644)
}
