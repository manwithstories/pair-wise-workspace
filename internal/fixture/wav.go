// Package fixture generates deterministic WAV inputs for the relay demo and
// for the damaged-input scenarios. Every fixture is built from a seed so a
// repeated run reproduces the same bytes and the same per-segment hashes.
package fixture

import (
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"

	"relay/internal/fault"
)

// Spec describes a synthetic input.
type Spec struct {
	Seed       int64
	SampleRate int
	BitDepth   int
	Channels   int
	Frames     int
	Amplitude  float64 // fraction of full scale
	Frequency  float64 // hertz
}

// DefaultSpec returns a spec with sane defaults for a seeded relay run.
func DefaultSpec(seed int64, frames int) Spec {
	return Spec{Seed: seed, SampleRate: 44100, BitDepth: 16, Channels: 2, Frames: frames, Amplitude: 0.35, Frequency: 440}
}

// Encode builds an integer PCM WAV in memory. Bit depths 16, 24 and 32 are
// supported and samples are interleaved by channel.
func Encode(s Spec) ([]byte, error) {
	if s.SampleRate < 1 || s.SampleRate > 768000 {
		return nil, fault.New(fault.ClassUsage, fault.CodeSampleRate, "fixture.encode", "sample rate out of range")
	}
	if s.Channels < 1 || s.Channels > 8 {
		return nil, fault.New(fault.ClassUsage, fault.CodeChannels, "fixture.encode", "channel count outside 1..8")
	}
	if s.BitDepth != 16 && s.BitDepth != 24 && s.BitDepth != 32 {
		return nil, fault.New(fault.ClassUsage, fault.CodeBitDepth, "fixture.encode", "bit depth outside 16/24/32")
	}
	if s.Frames < 0 {
		return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "fixture.encode", "negative frame count")
	}
	const headerLen = 44
	blockAlign := s.Channels * s.BitDepth / 8
	dataSize := s.Frames * blockAlign
	out := make([]byte, headerLen+dataSize)
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(headerLen+dataSize-8))
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1) // integer PCM
	binary.LittleEndian.PutUint16(out[22:24], uint16(s.Channels))
	binary.LittleEndian.PutUint32(out[24:28], uint32(s.SampleRate))
	binary.LittleEndian.PutUint32(out[28:32], uint32(s.SampleRate*blockAlign))
	binary.LittleEndian.PutUint16(out[32:34], uint16(blockAlign))
	binary.LittleEndian.PutUint16(out[34:36], uint16(s.BitDepth))
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(dataSize))

	rng := rand.New(rand.NewPCG(uint64(s.Seed), uint64(s.Seed)*0x9e3779b97f4a7c15+1))
	phase := make([]float64, s.Channels)
	for c := range phase {
		phase[c] = rng.Float64() * 2 * math.Pi
	}
	full := float64(int64(1)<<uint(s.BitDepth-1)) - 1
	bytesPer := s.BitDepth / 8
	for i := 0; i < s.Frames; i++ {
		for c := 0; c < s.Channels; c++ {
			t := float64(i) / float64(s.SampleRate)
			detune := 1 + 0.07*float64(c)
			v := s.Amplitude * math.Sin(2*math.Pi*s.Frequency*detune*t+phase[c])
			v += 0.03 * s.Amplitude * math.Sin(2*math.Pi*3*s.Frequency*t+phase[c])
			q := int64(math.Round(v * full))
			if q > int64(full) {
				q = int64(full)
			}
			if q < -int64(full)-1 {
				q = -int64(full) - 1
			}
			off := headerLen + (i*s.Channels+c)*bytesPer
			u := uint32(int32(q))
			for b := 0; b < bytesPer; b++ {
				out[off+b] = byte(u >> (8 * b))
			}
		}
	}
	return out, nil
}

// Write encodes s and writes it to path, refusing paths whose directory does
// not exist.
func Write(path string, s Spec) error {
	if path == "" {
		return fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "fixture.write", "empty output path")
	}
	dir := filepath.Dir(filepath.Clean(path))
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fault.New(fault.ClassUsage, fault.CodeUnsafePath, "fixture.write", "output directory does not exist").WithPath(path)
	}
	b, err := Encode(s)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return fault.New(fault.ClassUsage, fault.CodeUnsafePath, "fixture.write", "cannot write fixture").WithPath(path).Wrap(err)
	}
	return nil
}

// Damage describes a mutation of a valid fixture.
type Damage string

const (
	DamageTruncate    Damage = "truncated"
	DamageBadAlign    Damage = "bad_align"
	DamagePartialData Damage = "partial_frame"
	DamageOddChunk    Damage = "odd_chunk"
	DamageBadRIFFLen  Damage = "riff_length"
	DamageFloatFormat Damage = "float_format"
	DamageTooManyCh   Damage = "channels"
)

// Apply mutates a valid WAV image in place and returns the new bytes.
func Apply(b []byte, d Damage) ([]byte, error) {
	switch d {
	case DamageTruncate:
		// Cut the file in the middle of the data payload and leave the RIFF
		// length claiming the original size.
		if len(b) < 60 {
			return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "fixture.damage", "fixture too small")
		}
		return append([]byte(nil), b[:len(b)/3]...), nil
	case DamageBadAlign:
		c := append([]byte(nil), b...)
		binary.LittleEndian.PutUint16(c[32:34], 6) // block align disagrees with ch*bits/8
		return c, nil
	case DamagePartialData:
		c := append([]byte(nil), b...)
		off := dataChunkOffset(c)
		if off < 0 {
			return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "fixture.damage", "no data chunk")
		}
		size := int(binary.LittleEndian.Uint32(c[off+4 : off+8]))
		c = c[:off+8+size-1]
		binary.LittleEndian.PutUint32(c[off+4:off+8], uint32(size-1))
		binary.LittleEndian.PutUint32(c[4:8], uint32(len(c)-8))
		return c, nil
	case DamageOddChunk:
		c := append([]byte(nil), b...)
		off := dataChunkOffset(c)
		if off < 0 {
			return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "fixture.damage", "no data chunk")
		}
		junk := []byte("JUNK\x05\x00\x00\x00abcde\x00")
		c = append(c[:off], append(junk, c[off:]...)...)
		binary.LittleEndian.PutUint32(c[4:8], uint32(len(c)-8))
		return c, nil
	case DamageBadRIFFLen:
		c := append([]byte(nil), b...)
		binary.LittleEndian.PutUint32(c[4:8], uint32(len(c)-1))
		return c, nil
	case DamageFloatFormat:
		c := append([]byte(nil), b...)
		binary.LittleEndian.PutUint16(c[20:22], 3) // IEEE float
		return c, nil
	case DamageTooManyCh:
		c := append([]byte(nil), b...)
		binary.LittleEndian.PutUint16(c[22:24], 9)
		return c, nil
	}
	return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "fixture.damage", fmt.Sprintf("unknown damage %q", d))
}

// Damages lists the mutations used by the damaged verification scenario.
func Damages() []Damage {
	return []Damage{DamageTruncate, DamageBadAlign, DamagePartialData, DamageFloatFormat, DamageTooManyCh}
}

func dataChunkOffset(b []byte) int {
	if len(b) < 12 {
		return -1
	}
	for off := 12; off+8 <= len(b); {
		id := string(b[off : off+4])
		size := int(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		if id == "data" {
			return off
		}
		off += 8 + size + size&1
	}
	return -1
}

// SeedFingerprint is a short hex fingerprint of a fixture, useful in logs.
func SeedFingerprint(seed int64) string {
	h := fnv.New64a()
	fmt.Fprintf(h, "%d", seed)
	return fmt.Sprintf("%016x", h.Sum64())
}
