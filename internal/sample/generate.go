// Package sample generates all fixtures and fault-injected frames from Go
// code: healthy PNG payloads plus the four required bad-case classes
// (truncated PNG, corrupted PNG CRC, manifest digest mismatch, tampered
// cache content). Nothing is checked in as binary; every asset is rebuilt
// deterministically from a seed.
package sample

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"

	"relay/internal/clock"
	"relay/internal/source"
)

// Fault selects which bad-case class to inject.
type Fault string

const (
	FaultNone        Fault = ""
	FaultTruncation  Fault = "truncation"
	FaultCRC         Fault = "crc"
	FaultDigest      Fault = "digest"
	FaultCacheTamper Fault = "cache_tamper"
)

// Config describes one generated workload.
type Config struct {
	Seed    int64
	Tracks int
	Frames int64
	Width  int
	Height int
	Rate   clock.Rate
}

// DefaultConfig returns the acceptance-workload shape (240/3/640x360).
func DefaultConfig(seed int64, tracks int, frames int64) Config {
	return Config{
		Seed: seed, Tracks: tracks, Frames: frames,
		Width: 640, Height: 360, Rate: clock.Rate{Num: 25, Den: 1},
	}
}

// Asset is one generated frame: its manifest record and PNG bytes.
type Asset struct {
	Rec  source.FrameRecord
	PNG  []byte
	Fault Fault
}

// TrackName maps a track index to a stable track identifier.
func TrackName(i int) string {
	names := []string{"main", "backup", "logo"}
	if i < len(names) {
		return names[i]
	}
	return "extra"
}

// GenerateFrame builds a deterministic PNG for one track/seq pair and
// applies the requested fault. The returned record's SHA256 always matches
// the produced bytes except for FaultDigest, which deliberately records a
// wrong digest to exercise the whole-frame digest path.
func GenerateFrame(cfg Config, trackIdx, seq int64, fault Fault) Asset {
	rng := rand.New(rand.NewSource(cfg.Seed*1_000_003 + trackIdx*7919 + seq))
	w, h := cfg.Width, cfg.Height
	if TrackName(int(trackIdx)) == "logo" {
		w, h = 80, 45 // station-logo track is a smaller overlay
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	base := byte(rng.Intn(200))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{
				R: base + byte(x%200),
				G: byte((y + int(seq)) % 256),
				B: byte(rng.Intn(256)),
				A: 255,
			})
		}
	}
	var buf pngBuffer
	_ = png.Encode(&buf, img)
	data := buf.Bytes()
	track := TrackName(int(trackIdx))
	rec := source.FrameRecord{
		Node:     "edge-1",
		Track:    track,
		Seq:      seq,
		PTS:      seq,
		Timebase: cfg.Rate,
		Width:    w,
		Height:   h,
		Path:     filepath.Join(track, frameName(seq)),
	}

	switch fault {
	case FaultTruncation:
		// Drop the trailing IEND chunk region; EOF offset equals new length.
		data = data[:len(data)-12]
	case FaultCRC:
		data = injectCRCFlip(data)
	case FaultDigest:
		// Bytes stay valid; record an intentionally wrong digest.
		rec.SHA256 = hex.EncodeToString(make([]byte, 32)) // all-zero digest
		return Asset{Rec: rec, PNG: data, Fault: fault}
	case FaultCacheTamper:
		// Handled by the store layer; emit a healthy frame here and let the
		// pipeline rewrite the cached blob after first write.
	}
	sum := sha256.Sum256(data)
	rec.SHA256 = hex.EncodeToString(sum[:])
	return Asset{Rec: rec, PNG: data, Fault: fault}
}

// injectCRCFlip flips the first byte of the IHDR body so the stored CRC no
// longer matches, while keeping the stream length intact.
func injectCRCFlip(data []byte) []byte {
	out := append([]byte{}, data...)
	sigLen := len(pngSignature)
	// sig(8) | length(4) | type(4) | body[0]
	out[sigLen+4+4] ^= 0xFF
	return out
}

// pngSignature is duplicated locally to keep the sample package decoupled
// from source's unexported identifier.
var pngSignature = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

func frameName(seq int64) string {
	return "frame-" + leftPad(seq) + ".png"
}

func leftPad(seq int64) string {
	const width = 6
	b := make([]byte, width)
	for i := width - 1; i >= 0; i-- {
		b[i] = byte('0' + seq%10)
		seq /= 10
	}
	return string(b)
}

// WriteMaterialized lays assets out under root: PNGs under <track>/ and a
// JSONL manifest per track, returning the manifest paths.
func WriteMaterialized(root string, assets []Asset) ([]string, error) {
	manifests := map[string]*os.File{}
	var paths []string
	for _, a := range assets {
		dir := filepath.Join(root, a.Rec.Track)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(a.Rec.Path)), a.PNG, 0o644); err != nil {
			return nil, err
		}
		mf, ok := manifests[a.Rec.Track]
		if !ok {
			p := filepath.Join(root, a.Rec.Track+".jsonl")
			f, err := os.Create(p)
			if err != nil {
				return nil, err
			}
			manifests[a.Rec.Track] = f
			paths = append(paths, p)
			mf = f
		}
		line, err := jsonLine(a.Rec)
		if err != nil {
			return nil, err
		}
		if _, err := mf.Write(append(line, '\n')); err != nil {
			return nil, err
		}
	}
	for _, f := range manifests {
		f.Close()
	}
	return paths, nil
}

// pngBuffer is a minimal bytes.Buffer alias kept so imports stay explicit.
type pngBuffer struct{ b []byte }

func (p *pngBuffer) Write(b []byte) (int, error) { p.b = append(p.b, b...); return len(b), nil }
func (p *pngBuffer) Bytes() []byte               { return p.b }

// Uint32 helper retained for fault tooling that needs chunk offsets.
func jsonLine(rec source.FrameRecord) ([]byte, error) {
	return json.Marshal(rec)
}
