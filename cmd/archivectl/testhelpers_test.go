package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

// encodeWAV builds a canonical PCM WAV container for tests.
func encodeWAV(t *testing.T, rate uint32, bits, ch int, samples []int32) []byte {
	t.Helper()
	bps := bits / 8
	frames := len(samples) / ch
	data := make([]byte, frames*ch*bps)
	for i, v := range samples {
		switch bps {
		case 2:
			binary.LittleEndian.PutUint16(data[i*2:], uint16(int16(v)))
		case 3:
			data[i*3], data[i*3+1], data[i*3+2] = byte(v), byte(v>>8), byte(v>>16)
		default:
			binary.LittleEndian.PutUint32(data[i*4:], uint32(v))
		}
	}
	blockAlign := ch * bps
	out := make([]byte, 44, 44+len(data))
	copy(out[0:], "RIFF")
	binary.LittleEndian.PutUint32(out[4:], uint32(36+len(data)))
	copy(out[8:], "WAVE")
	copy(out[12:], "fmt ")
	binary.LittleEndian.PutUint32(out[16:], 16)
	binary.LittleEndian.PutUint16(out[20:], 1)
	binary.LittleEndian.PutUint16(out[22:], uint16(ch))
	binary.LittleEndian.PutUint32(out[24:], rate)
	binary.LittleEndian.PutUint32(out[28:], rate*uint32(blockAlign))
	binary.LittleEndian.PutUint16(out[32:], uint16(blockAlign))
	binary.LittleEndian.PutUint16(out[34:], uint16(bits))
	copy(out[36:], "data")
	binary.LittleEndian.PutUint32(out[40:], uint32(len(data)))
	return append(out, data...)
}

// digestRange hashes raw little-endian PCM for frames [start,end), matching
// the recover block digest definition.
func digestRange(samples []int32, ch, bits int, start, end int64) string {
	h := sha256.New()
	var b [4]byte
	for i := start * int64(ch); i < end*int64(ch); i++ {
		switch bits {
		case 16:
			binary.LittleEndian.PutUint16(b[:2], uint16(int16(samples[i])))
			h.Write(b[:2])
		case 24:
			b[0], b[1], b[2] = byte(samples[i]), byte(samples[i]>>8), byte(samples[i]>>16)
			h.Write(b[:3])
		default:
			binary.LittleEndian.PutUint32(b[:], uint32(samples[i]))
			h.Write(b[:])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
