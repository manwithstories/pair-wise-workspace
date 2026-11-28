package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"

	"github.com/clearliu/archivectl/internal/fault"
	"github.com/clearliu/archivectl/internal/normalize"
)

// writeWAV writes a canonical 16/24/32-bit PCM WAV container for the
// normalized render.  The header is written with placeholder sizes and patched
// on completion so the whole file is streamed in one pass.
func writeWAV(w io.WriteSeeker, norm *normalize.Result) error {
	if norm.Bits != 16 && norm.Bits != 24 && norm.Bits != 32 {
		return fault.Formatf("master", "unsupported bit depth %d", norm.Bits)
	}
	bps := norm.Bits / 8
	blockAlign := norm.Channels * bps
	frames := len(norm.Frames)
	dataBytes := int64(frames) * int64(blockAlign)

	hdr := make([]byte, 44)
	copy(hdr[0:], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:], uint32(36+dataBytes))
	copy(hdr[8:], "WAVE")
	copy(hdr[12:], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:], 16)
	binary.LittleEndian.PutUint16(hdr[20:], 1) // PCM
	binary.LittleEndian.PutUint16(hdr[22:], uint16(norm.Channels))
	binary.LittleEndian.PutUint32(hdr[24:], norm.Rate)
	binary.LittleEndian.PutUint32(hdr[28:], norm.Rate*uint32(blockAlign))
	binary.LittleEndian.PutUint16(hdr[32:], uint16(blockAlign))
	binary.LittleEndian.PutUint16(hdr[34:], uint16(norm.Bits))
	copy(hdr[36:], "data")
	binary.LittleEndian.PutUint32(hdr[40:], uint32(dataBytes))
	if _, err := w.Write(hdr); err != nil {
		return fault.New(fault.KindUnknown, "master", fmt.Sprintf("write header: %v", err))
	}

	// Encode in bounded batches so a long render never builds one giant slice.
	const batchFrames = 4096
	var b [4]byte
	for start := 0; start < frames; start += batchFrames {
		end := start + batchFrames
		if end > frames {
			end = frames
		}
		buf := make([]byte, 0, (end-start)*blockAlign)
		for i := start; i < end; i++ {
			for _, s := range norm.Frames[i].Samples {
				switch norm.Bits {
				case 16:
					binary.LittleEndian.PutUint16(b[:2], uint16(int16(s)))
					buf = append(buf, b[0], b[1])
				case 24:
					b[0], b[1], b[2] = byte(s), byte(s>>8), byte(s>>16)
					buf = append(buf, b[:3]...)
				default:
					binary.LittleEndian.PutUint32(b[:], uint32(s))
					buf = append(buf, b[:4]...)
				}
			}
		}
		if _, err := w.Write(buf); err != nil {
			return fault.New(fault.KindUnknown, "master", fmt.Sprintf("write PCM: %v", err))
		}
	}
	return nil
}

// sha256String hashes a string, used for composite journal digests.
func sha256String(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
