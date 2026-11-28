package main

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"

	"archivecheck/internal/media"
)

// faultKind names one deterministic corruption class.
type faultKind string

const (
	faultTruncated faultKind = "truncated_image"
	faultHash      faultKind = "hash_mismatch"
	faultDupStamp  faultKind = "duplicate_timestamp"
	faultOverflow  faultKind = "timebase_overflow"
)

// faultPlan maps each injectable corruption to a global sample index. The
// main run only carries faults the per-layer isolation path can absorb
// (truncated image, wrong digest); timestamp and timebase faults are exercised
// by the dedicated probes because they invalidate a whole manifest.
type faultPlan map[faultKind]int

// seeder renders a reproducible source tree from the CLI seed. Every image is
// generated from the seed and frame numbers only.
type seeder struct {
	cfg    demoConfig
	width  int
	height int
	tracks []string
	rng    *rand.Rand
	plan   faultPlan
	dir    string
}

const seedFrameWidth, seedFrameHeight = 128, 96

func newSeeder(c demoConfig, dir string) *seeder {
	s := &seeder{cfg: c, width: seedFrameWidth, height: seedFrameHeight, dir: dir,
		rng: rand.New(rand.NewPCG(uint64(c.Seed), 0x9e3779b97f4a7c15))}
	for i := 0; i < c.Tracks; i++ {
		s.tracks = append(s.tracks, fmt.Sprintf("reel%d", i+1))
	}
	s.plan = s.buildFaultPlan()
	return s
}

func (s *seeder) buildFaultPlan() faultPlan {
	plan := faultPlan{}
	if s.cfg.FaultSet == "none" {
		return plan
	}
	n := s.cfg.Frames
	spread := []struct {
		kind faultKind
		at   int
	}{
		{faultTruncated, n / 10},
		{faultHash, n / 4},
	}
	used := map[int]bool{}
	for _, sp := range spread {
		idx := sp.at
		if idx < 1 {
			idx = 1
		}
		if idx >= n {
			idx = n - 1
		}
		for used[idx] {
			idx = (idx + 1) % n
			if idx == 0 {
				idx = 1
			}
		}
		used[idx] = true
		plan[sp.kind] = idx
	}
	return plan
}

// kindAt reports the injected fault for a global sample index. Iteration is
// ordered by sorted kind so a shared index resolves deterministically.
func (p faultPlan) kindAt(global int) faultKind {
	var kinds []faultKind
	for k := range p {
		kinds = append(kinds, k)
	}
	sort.Slice(kinds, func(i, j int) bool { return kinds[i] < kinds[j] })
	for _, k := range kinds {
		if p[k] == global {
			return k
		}
	}
	return ""
}

// image renders one source frame. Colours depend only on track and local
// frame number so byte-for-byte reruns are possible.
func (s *seeder) image(track, local int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, s.width, s.height))
	base := color.RGBA{
		R: uint8(20 + (track*67+local*3)%200),
		G: uint8(10 + (local*11)%220),
		B: uint8(30 + (track*41+local*7)%190),
		A: 255,
	}
	draw.Draw(img, img.Bounds(), &image.Uniform{C: base}, image.Point{}, draw.Src)
	bx, by := (local*5)%s.width, (local*3)%s.height
	draw.Draw(img, image.Rect(bx, by, min(bx+8, s.width), min(by+6, s.height)),
		&image.Uniform{C: color.RGBA{R: 250, G: 250, B: 250, A: 255}}, image.Point{}, draw.Src)
	return img
}

type manifestRecord struct {
	Sequence  int    `json:"sequence"`
	Timestamp *int64 `json:"timestamp"`
	SHA256    string `json:"sha256"`
	Source    string `json:"source"`
}

type manifestHead struct {
	Version        string `json:"version"`
	Track          string `json:"track"`
	TicksPerSecond int64  `json:"ticks_per_second"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
}

// writeAll renders every track's frames and manifest under src/. It returns
// manifest paths relative to the bundle root plus how many corrupted frames
// were planted.
func (s *seeder) writeAll() ([]string, int, error) {
	var manifests []string
	planted := 0
	for ti, track := range s.tracks {
		dir := filepath.Join(s.dir, "src", track)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, 0, fmt.Errorf("create %s: %w", dir, err)
		}
		f, err := os.Create(filepath.Join(dir, "manifest.jsonl"))
		if err != nil {
			return nil, 0, fmt.Errorf("create manifest: %w", err)
		}
		enc := json.NewEncoder(f)
		head := manifestHead{Version: "sequence/v1", Track: track,
			TicksPerSecond: s.cfg.SampleRate, Width: s.width, Height: s.height}
		if err := enc.Encode(head); err != nil {
			f.Close()
			return nil, 0, err
		}
		for local := 0; local < s.trackLen(ti); local++ {
			kind := faultKind("")
			if ti == 0 {
				kind = s.plan.kindAt(local)
			}
			png, sum, err := s.frame(ti, local, kind)
			if err != nil {
				f.Close()
				return nil, 0, err
			}
			if kind != "" {
				planted++
			}
			name := fmt.Sprintf("%05d.png", local)
			if err := os.WriteFile(filepath.Join(dir, name), png, 0o644); err != nil {
				f.Close()
				return nil, 0, fmt.Errorf("write frame: %w", err)
			}
			ticks := int64(local)
			rec := manifestRecord{Sequence: local, Timestamp: &ticks, SHA256: sum,
				Source: fmt.Sprintf("%s/%s", track, name)}
			if err := enc.Encode(rec); err != nil {
				f.Close()
				return nil, 0, err
			}
		}
		if err := f.Close(); err != nil {
			return nil, 0, err
		}
		manifests = append(manifests, filepath.ToSlash(filepath.Join("src", track, "manifest.jsonl")))
	}
	return manifests, planted, nil
}

// frame encodes one source frame, applying the fault's on-disk corruption.
// A hash fault stores valid PNG bytes but records a wrong digest; a truncated
// fault stores a half file whose digest matches those short bytes.
func (s *seeder) frame(track, local int, kind faultKind) ([]byte, string, error) {
	pngBytes, sum, err := media.EncodePNG(s.image(track, local))
	if err != nil {
		return nil, "", err
	}
	switch kind {
	case faultTruncated:
		pngBytes = pngBytes[:len(pngBytes)/2]
		sum = media.SHA256Bytes(pngBytes)
	case faultHash:
		sum = media.SHA256Bytes([]byte(fmt.Sprintf("corrupt-%d-%d-%d", s.cfg.Seed, track, local)))
	}
	return pngBytes, sum, nil
}

// trackLen returns how many frames a track carries. Upper layers are shorter
// so the timeline has genuine tail gaps after they end; the base track spans
// the full cfg.Frames run, so the plan has exactly cfg.Frames samples.
func (s *seeder) trackLen(track int) int {
	step := s.cfg.Frames / (2 * s.cfg.Tracks)
	if step < 1 {
		step = 1
	}
	n := s.cfg.Frames - track*step
	if n < 1 {
		n = 1
	}
	return n
}

// trackLayers lists the layer order and opacity used by the demo.
func (s *seeder) trackLayers() []layerPlan {
	out := make([]layerPlan, len(s.tracks))
	for i, name := range s.tracks {
		layer := layerPlan{Name: name, Layer: i, Opacity: 1.0}
		if i > 0 {
			layer.Opacity = 0.35 + 0.1*float64(i)
		}
		out[i] = layer
	}
	return out
}
