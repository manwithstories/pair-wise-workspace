package audio

import "math"

// PCM helpers shared by the fixture writer and the processing pipeline.
// On-wire mpx audio payloads are interleaved little-endian signed 16-bit
// samples; the pipeline works internally on planar float64 in [-1, 1].

// DecodeInterleavedS16 splits an interleaved s16le buffer into planar
// float64 channels and returns the number of complete frames.
func DecodeInterleavedS16(b []byte, channels int) (planar [][]float64, frames int) {
	if channels <= 0 {
		return nil, 0
	}
	frames = len(b) / (2 * channels)
	planar = make([][]float64, channels)
	for c := range planar {
		planar[c] = make([]float64, frames)
	}
	for i := 0; i < frames; i++ {
		for c := 0; c < channels; c++ {
			lo := b[2*(i*channels+c)]
			hi := b[2*(i*channels+c)+1]
			v := int16(uint16(lo) | uint16(hi)<<8)
			planar[c][i] = float64(v) / 32768.0
		}
	}
	return planar, frames
}

// EncodeInterleavedS16 converts planar float64 channels back to interleaved
// s16le, clipping out-of-range values deterministically.
func EncodeInterleavedS16(planar [][]float64) []byte {
	channels := len(planar)
	if channels == 0 {
		return nil
	}
	frames := len(planar[0])
	out := make([]byte, 2*channels*frames)
	for i := 0; i < frames; i++ {
		for c := 0; c < channels; c++ {
			s := clipS16(planar[c][i])
			v := int16(math.Round(s * 32767.0))
			idx := 2 * (i*channels + c)
			out[idx] = byte(uint16(v))
			out[idx+1] = byte(uint16(v) >> 8)
		}
	}
	return out
}

func clipS16(v float64) float64 {
	if v > 1 {
		return 1
	}
	if v < -1 {
		return -1
	}
	return v
}

// IsSilence reports whether a frame window is digital silence.
func IsSilence(planar [][]float64) bool {
	for _, ch := range planar {
		for _, v := range ch {
			if v != 0 {
				return false
			}
		}
	}
	return true
}
