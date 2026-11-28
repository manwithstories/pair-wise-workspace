// Package demo generates a self-contained local bundle (HLS + DASH manifests
// and segment files) and runs the full RelayForge pipeline over it. Nothing is
// fetched from the network and no fixture is stored in the repository.
package demo

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"relayforge/internal/flow"
	"relayforge/internal/timebase"
)

// Case selects the generated scenario.
type Case string

const (
	CaseClean   Case = "clean"
	CaseCorrupt Case = "corrupt"
	CaseRecover Case = "recover"
)

// SegmentDuration is the exact per-segment duration: 6.006 s.
const SegmentDuration = 6006 * timebase.Duration(timebase.NanosPerMilli)

// Spec describes one generated bundle.
type Spec struct {
	Case       Case
	Seed       int64
	Segments   int
	Renditions int
	Queue      int
	Losses     int
	Retries    int
}

// DefaultSpec returns the documented demo parameters.
func DefaultSpec(c Case) Spec {
	switch c {
	case CaseCorrupt:
		return Spec{Case: c, Seed: 17, Segments: 16, Renditions: 3, Queue: 4, Retries: 2}
	case CaseRecover:
		return Spec{Case: c, Seed: 17, Segments: 12, Renditions: 1, Queue: 4, Losses: 12, Retries: 2}
	default:
		return Spec{Case: CaseClean, Seed: 17, Segments: 48, Renditions: 3, Queue: 4, Retries: 2}
	}
}

// Normalized fills defaults and validates bounds.
func (s Spec) Normalized() (Spec, error) {
	if s.Case == "" {
		s.Case = CaseClean
	}
	switch s.Case {
	case CaseClean, CaseCorrupt, CaseRecover:
	default:
		return s, timebase.New(timebase.StageArgs, "case-invalid",
			"unknown case %q (want clean|corrupt|recover)", s.Case)
	}
	if s.Segments <= 0 {
		s.Segments = DefaultSpec(s.Case).Segments
	}
	if s.Renditions <= 0 {
		s.Renditions = DefaultSpec(s.Case).Renditions
	}
	if s.Queue <= 0 {
		s.Queue = flow.DefaultQueue
	}
	if s.Retries < 0 {
		return s, timebase.New(timebase.StageArgs, "retries-invalid", "retries must be >= 0, got %d", s.Retries)
	}
	if s.Losses < 0 {
		return s, timebase.New(timebase.StageArgs, "losses-invalid", "losses must be >= 0, got %d", s.Losses)
	}
	if s.Segments > 5000 {
		return s, timebase.New(timebase.StageArgs, "segments-limit", "segments %d exceeds 5000", s.Segments)
	}
	if s.Renditions > 6 {
		return s, timebase.New(timebase.StageArgs, "renditions-limit", "renditions %d exceeds 6", s.Renditions)
	}
	if s.Queue > 64 {
		return s, timebase.New(timebase.StageArgs, "queue-limit", "queue %d exceeds 64", s.Queue)
	}
	if s.Case == CaseRecover && s.Losses > s.Segments {
		return s, timebase.New(timebase.StageArgs, "losses-invalid",
			"losses %d exceeds the %d segments available", s.Losses, s.Segments)
	}
	return s, nil
}

// AudioRendition is the ID of the generated audio track. It is included as
// one of the renditions whenever more than one is requested, so alignment and
// av_sync_max_ms cover a real A/V pair rather than video alone.
const AudioRendition = "aac"

// RenditionNames returns rendition IDs highest-bitrate first: video layers
// vN..v1 followed by the audio track. A single-rendition sample is video only.
func (s Spec) RenditionNames() []string {
	video := s.Renditions
	if video > 1 {
		video--
	} else {
		video = s.Renditions
	}
	names := make([]string, 0, s.Renditions)
	for i := 0; i < video; i++ {
		names = append(names, fmt.Sprintf("v%d", video-i))
	}
	if s.Renditions > 1 {
		names = append(names, AudioRendition)
	}
	return names
}

// Bundle describes the generated tree.
type Bundle struct {
	Root       string
	EntryHLS   string
	EntryDASH  string
	Renditions []string
	Segments   int
	// Tasks are the segment files to verify, in deterministic order.
	Tasks []flow.SegmentTask
	// Corrupt lists deliberately injected material faults.
	Corrupt []InjectedFault
	// LossSchedule maps a bundle-relative segment to the number of attempts
	// that fail transiently. A value greater than Retries is unrecoverable.
	LossSchedule map[string]int
	// SideFiles are manifests that are intentionally unparseable and are
	// checked separately from the main entry points.
	SideFiles []string
	// BoundaryFiles are manifests that must parse but exercise an inexact
	// timebase; the runner verifies their rounded timestamps explicitly.
	BoundaryFiles []string
	// MissingAbs is a referenced segment deliberately removed from disk.
	MissingAbs string
	// DuplicateURI is the media reference a playlist repeats; it stays on
	// disk because the first occurrence still points at it.
	DuplicateURI string
	// Entries lists every generated file, bundle-relative and sorted.
	Entries []string
}

// Generate writes the bundle under root.
func Generate(root string, spec Spec) (*Bundle, error) {
	spec, err := spec.Normalized()
	if err != nil {
		return nil, err
	}
	if root == "" {
		return nil, timebase.New(timebase.StageArgs, "root-empty", "bundle root is required")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, timebase.Wrap(err, timebase.StageInput, "root-invalid", "resolve bundle root")
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return nil, timebase.Wrap(err, timebase.StageInput, "mkdir", "create bundle root")
	}
	b := &Bundle{
		Root:         absRoot,
		EntryHLS:     "hls/master.m3u8",
		EntryDASH:    "dash/manifest.mpd",
		Segments:     spec.Segments,
		Renditions:   spec.RenditionNames(),
		LossSchedule: map[string]int{},
	}
	if err := b.writeSegments(spec); err != nil {
		return nil, err
	}
	if err := b.writeHLS(spec); err != nil {
		return nil, err
	}
	if err := b.writeDASH(spec); err != nil {
		return nil, err
	}
	if spec.Case == CaseCorrupt {
		if err := b.injectCorruption(spec); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (b *Bundle) writeSegments(spec Spec) error {
	render := defaultRender(spec.Seed)
	for _, name := range b.Renditions {
		for n := int64(0); n < int64(spec.Segments); n++ {
			size := 640 + int(n%5)*64
			payload := render(name, n, size)
			rel := fmt.Sprintf("segments/%s/seg-%05d.m4s", name, n)
			body := append([]byte(flow.ChunkHeader(n, payload)), payload...)
			if err := b.write(rel, body); err != nil {
				return err
			}
			b.Tasks = append(b.Tasks, flow.SegmentTask{
				Rendition: name,
				Track:     trackFor(name),
				Number:    n,
				URI:       rel,
				Abs:       filepath.Join(b.Root, filepath.FromSlash(rel)),
			})
			if spec.Case == CaseRecover && int(n) < spec.Losses {
				// One lost attempt per selected segment, except the final
				// selection which exhausts every retry. With 12 losses and 2
				// retries that yields 11 recoveries (91.67%).
				attempts := 1
				if int(n) == spec.Losses-1 {
					attempts = spec.Retries + 1
				}
				b.LossSchedule[rel] = attempts
			}
		}
	}
	return nil
}

// defaultRender is a deterministic hash stream keyed by (seed, rendition,
// segment). It is not a PRNG for security; only repeatability matters.
func defaultRender(seed int64) func(string, int64, int) []byte {
	return func(rendition string, number int64, size int) []byte {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s:%d", seed, rendition, number)))
		out := make([]byte, size)
		for i := range out {
			out[i] = sum[i%len(sum)]
		}
		return out
	}
}

// write stores one bundle-relative file and records it in Entries.
func (b *Bundle) write(rel string, body []byte) error {
	abs := filepath.Join(b.Root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return timebase.Wrap(err, timebase.StageInput, "mkdir", "create %s", filepath.Dir(rel))
	}
	if err := os.WriteFile(abs, body, 0o644); err != nil {
		return timebase.Wrap(err, timebase.StageInput, "write", "write %s", rel)
	}
	b.Entries = append(b.Entries, rel)
	return nil
}

func trackFor(name string) string {
	if name == AudioRendition {
		return "audio"
	}
	return "video"
}

// lowestVideo returns the video rendition with the smallest bandwidth, which
// is never the alignment anchor. Corrupt-case drift is applied here so the
// anchor grid stays exact and the fault is attributed to the drifting layer.
func (b *Bundle) lowestVideo() string {
	best := ""
	var bestBW int64 = -1
	for _, name := range b.Renditions {
		if trackFor(name) != "video" {
			continue
		}
		bw := bandwidthFor(name)
		if bestBW < 0 || bw < bestBW {
			best, bestBW = name, bw
		}
	}
	if best == "" && len(b.Renditions) > 0 {
		best = b.Renditions[len(b.Renditions)-1]
	}
	return best
}

// nonAnchorNonLowest returns a rendition distinct from the anchor and from
// the lowest-bitrate video layer, preferring audio. It falls back to the first
// rendition if no such layer exists.
func (b *Bundle) nonAnchorNonLowest() string {
	anchor := b.highestVideo()
	lowest := b.lowestVideo()
	for _, name := range b.Renditions {
		if trackFor(name) == "audio" && name != anchor && name != lowest {
			return name
		}
	}
	for _, name := range b.Renditions {
		if name != anchor && name != lowest {
			return name
		}
	}
	if len(b.Renditions) > 0 {
		return b.Renditions[0]
	}
	return ""
}

// highestVideo mirrors align's anchor choice: the video rendition with the
// largest bandwidth.
func (b *Bundle) highestVideo() string {
	best := ""
	var bestBW int64 = -1
	for _, name := range b.Renditions {
		if trackFor(name) != "video" {
			continue
		}
		if bw := bandwidthFor(name); bw > bestBW {
			best, bestBW = name, bw
		}
	}
	return best
}

// bandwidthFor ties bitrate to the rendition number so v1 is the lowest and the
// highest-numbered rendition is both the largest and the fastest.
func bandwidthFor(name string) int64 {
	if name == AudioRendition {
		return 128000
	}
	n := int64(1)
	if _, err := fmt.Sscanf(strings.TrimPrefix(name, "v"), "%d", &n); err != nil || n < 1 {
		n = 1
	}
	return 400000 * n
}

// resolutionWH splits the HLS-style resolution for the MPD width/height
// attributes.
func resolutionWH(name string) (int, int) {
	parts := strings.Split(resolutionFor(name), "x")
	var w, h int
	fmt.Sscanf(parts[0], "%d", &w)
	if len(parts) > 1 {
		fmt.Sscanf(parts[1], "%d", &h)
	}
	return w, h
}

func resolutionFor(name string) string {
	switch strings.TrimPrefix(name, "v") {
	case "3":
		return "1920x1080"
	case "2":
		return "1280x720"
	default:
		return "854x480"
	}
}
