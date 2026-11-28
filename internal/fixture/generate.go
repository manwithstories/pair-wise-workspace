// Package fixture generates deterministic sample preservation sets for the
// demo and for tests.  Every fixture is derived from an integer amplitude
// plan, so re-running the generator produces byte-identical copies and the
// same manifest digests on every run.
//
// The generated sets are:
//
//	clean/         primary and backup agree; nothing to recover
//	damaged/       primary truncated, backup fills the tail, layout and
//	               colour claims disagree but resolve by policy
//	unrecoverable/ a block whose checksum fails with no backup to cover it
//	invalid/       a container with an inconsistent block alignment
package fixture

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/clearliu/archivectl/internal/catalog"
)

// Set describes one generated fixture directory.
type Set struct {
	Dir         string
	Manifest    string
	Description string
}

// Generate writes every fixture set under out and returns them in order.
func Generate(out string) ([]Set, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, fmt.Errorf("fixture: create %s: %w", out, err)
	}
	var sets []Set
	gen := []func(string) (Set, error){genClean, genDamaged, genUnrecoverable, genInvalid}
	for _, g := range gen {
		s, err := g(out)
		if err != nil {
			return sets, err
		}
		sets = append(sets, s)
	}
	return sets, nil
}

// clip is a half-open amplitude region as a percentage of full scale.
type clip struct {
	start, end int64
	amp        int32 // 0..50, kept well below full scale so no frame clips
}

func amplitudeAt(plan []clip, frame int64) int32 {
	for _, c := range plan {
		if frame >= c.start && frame < c.end {
			return c.amp
		}
	}
	return 0
}

// render builds interleaved int32 samples for an amplitude plan.  The per-frame
// waveform is a deterministic triangle so neighbouring frames differ and
// fingerprints are content-sensitive.
func render(frames int64, channels int, plan []clip, rate uint32) []int32 {
	out := make([]int32, frames*int64(channels))
	full := int64(1) << 23 // 24-bit reference full scale
	for i := int64(0); i < frames; i++ {
		amp := amplitudeAt(plan, i)
		for c := 0; c < channels; c++ {
			if amp == 0 {
				out[i*int64(channels)+int64(c)] = 0
				continue
			}
			shape := int64((i*37 + int64(c)*101 + int64(rate)%97) % 200)
			shape -= 100
			v := int64(amp) * shape * full / 100 / 100
			out[i*int64(channels)+int64(c)] = int32(v)
		}
	}
	return out
}

// wavBytes assembles a canonical PCM WAV container.  iXML, when present, is
// written as its own chunk between fmt and data.
func wavBytes(rate uint32, bits, channels int, samples []int32, ixml []byte) []byte {
	bps := bits / 8
	frames := len(samples) / channels
	data := make([]byte, frames*channels*bps)
	for i, v := range samples {
		switch bits {
		case 16:
			binary.LittleEndian.PutUint16(data[i*2:], uint16(int16(v)))
		case 24:
			data[i*3], data[i*3+1], data[i*3+2] = byte(v), byte(v>>8), byte(v>>16)
		case 32:
			binary.LittleEndian.PutUint32(data[i*4:], uint32(v))
		}
	}
	blockAlign := channels * bps
	var body []byte
	fmtc := make([]byte, 16)
	binary.LittleEndian.PutUint16(fmtc[0:], 1)
	binary.LittleEndian.PutUint16(fmtc[2:], uint16(channels))
	binary.LittleEndian.PutUint32(fmtc[4:], rate)
	binary.LittleEndian.PutUint32(fmtc[8:], rate*uint32(blockAlign))
	binary.LittleEndian.PutUint16(fmtc[12:], uint16(blockAlign))
	binary.LittleEndian.PutUint16(fmtc[14:], uint16(bits))
	body = append(body, riffChunk("fmt ", fmtc)...)
	if len(ixml) > 0 {
		body = append(body, riffChunk("iXML", ixml)...)
	}
	body = append(body, riffChunk("data", data)...)
	hdr := make([]byte, 12)
	copy(hdr, "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:], uint32(4+len(body)))
	copy(hdr[8:], "WAVE")
	return append(hdr, body...)
}

func riffChunk(id string, payload []byte) []byte {
	h := make([]byte, 8, 8+len(payload)+1)
	copy(h, id)
	binary.LittleEndian.PutUint32(h[4:], uint32(len(payload)))
	h = append(h, payload...)
	if len(payload)%2 == 1 {
		h = append(h, 0)
	}
	return h
}

// chunkDigests hashes each block of raw little-endian PCM, matching the digest
// definition recover uses on decoded samples.
func chunkDigests(samples []int32, channels, bits int, chunk int64, startFrame int64) []catalog.ChunkDigest {
	frames := int64(len(samples) / channels)
	var out []catalog.ChunkDigest
	for start := startFrame; start < frames; start += chunk {
		end := start + chunk
		if end > frames {
			end = frames
		}
		h := sha256.New()
		var b [4]byte
		for i := start * int64(channels); i < end*int64(channels); i++ {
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
		out = append(out, catalog.ChunkDigest{Start: start, Frames: end - start, SHA256: hex.EncodeToString(h.Sum(nil))})
	}
	return out
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("fixture: mkdir for %s: %w", path, err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("fixture: write %s: %w", path, err)
	}
	return nil
}

func hashBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func writeManifest(dir string, m *catalog.Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("fixture: encode manifest: %w", err)
	}
	return writeFile(filepath.Join(dir, "manifest.json"), append(b, '\n'))
}

func i32(v int) *int { return &v }

func u32(v uint32) *uint32 { return &v }

func quadLayout(name string, order []string) catalog.LayoutClaim {
	m := map[string]string{}
	for i, r := range order {
		m[fmt.Sprintf("%d", i)] = r
	}
	return catalog.LayoutClaim{Name: name, Channels: len(order), Map: m}
}

func quadTarget() catalog.Target {
	return catalog.Target{Name: "pcm48-24-4", SampleRate: 48000, BitDepth: 24, Channels: 4, Layout: "quad"}
}
