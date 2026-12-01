// Package manifest defines the input manifest model and its validation:
// camera positions, file paths, stream mappings and edit intervals.
package manifest

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"mediad/internal/clock"
	"mediad/internal/fault"
)

// StreamBinding binds a manifest stream id to an mpx stream ordinal.
type StreamBinding struct {
	StreamID   string `json:"stream_id"`
	MPXIndex   int    `json:"mpx_index"`
	Role       string `json:"role"` // "audio" or "video"
	Channels   int    `json:"channels,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	// Optional may be missing from the source; the pipeline then emits
	// an explicit silence result instead of failing.
	Optional bool `json:"optional,omitempty"`
}

// Source is one camera-position media file.
type Source struct {
	ID       string          `json:"id"`
	Path     string          `json:"path"`
	Timebase [2]int64        `json:"timebase"` // [num, den]
	StartPts int64           `json:"start_pts"`
	Streams  []StreamBinding `json:"streams"`
}

// Edit is one timeline interval. Zero duration marks an empty edit: the
// output keeps the timeline slot but emits silence.
type Edit struct {
	ID       string `json:"id"`
	SourceID string `json:"source_id"` // empty => empty edit
	StreamID string `json:"stream_id"`
	StartPts int64  `json:"start_pts"`
	Duration int64  `json:"duration_ticks"`
}

// Manifest is the top-level input document.
type Manifest struct {
	ManifestID string   `json:"manifest_id"`
	Seed       int64    `json:"seed"`
	RootDir    string   `json:"root_dir"`
	Target     Target   `json:"target"`
	Sources    []Source `json:"sources"`
	Edits      []Edit   `json:"edits"`
}

// Target captures output audio normalization settings.
type Target struct {
	SampleRate int64   `json:"sample_rate"`
	Channels   int     `json:"channels"`
	LUFS       float64 `json:"lufs"`
	TruePeakDB float64 `json:"true_peak_db"`
}

// Load reads and validates a manifest.
func Load(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("manifest: decode: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate enforces uniqueness, path containment and timebase safety.
func (m *Manifest) Validate() error {
	if m.ManifestID == "" {
		return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest, "missing manifest_id")
	}
	if m.Target.SampleRate != clock.MasterRate {
		return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
			fmt.Sprintf("target sample rate must be %d", clock.MasterRate))
	}
	if m.Target.Channels != 2 {
		return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest, "target channels must be 2")
	}
	root, err := filepath.Abs(m.RootDir)
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	paths := map[string]bool{}
	for i := range m.Sources {
		s := &m.Sources[i]
		if s.ID == "" {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest, "source with empty id")
		}
		if ids[s.ID] {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
				"duplicate source id: "+s.ID)
		}
		ids[s.ID] = true
		if err := checkPath(root, s.Path, paths); err != nil {
			return err
		}
		if _, err := clock.New(s.Timebase[0], s.Timebase[1]); err != nil {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
				"source "+s.ID+" invalid timebase: "+err.Error())
		}
		if s.StartPts < 0 {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
				"source "+s.ID+" negative start_pts")
		}
		if err := checkStreamBindings(s); err != nil {
			return err
		}
	}
	return m.validateEdits(ids)
}

func checkPath(root, rel string, seen map[string]bool) error {
	if rel == "" || filepath.IsAbs(rel) {
		return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
			"path must be relative and non-empty: "+rel)
	}
	clean := filepath.Clean(rel)
	if strings.HasPrefix(clean, "..") || strings.Contains(clean, ".."+string(filepath.Separator)) {
		return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
			"path escapes root directory: "+rel)
	}
	abs := filepath.Join(root, clean)
	if !isWithin(root, abs) {
		return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
			"resolved path outside root: "+rel)
	}
	if seen[abs] {
		return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
			"duplicate source path: "+rel)
	}
	seen[abs] = true
	return nil
}

func isWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func checkStreamBindings(s *Source) error {
	sm := map[string]bool{}
	for _, b := range s.Streams {
		if b.StreamID == "" {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
				"source "+s.ID+" has empty stream id")
		}
		key := s.ID + "/" + b.StreamID
		if sm[key] {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
				"duplicate stream binding: "+key)
		}
		sm[key] = true
		if b.MPXIndex < 0 {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
				"negative mpx index in "+key)
		}
	}
	return nil
}

func (m *Manifest) validateEdits(ids map[string]bool) error {
	ed := map[string]bool{}
	for _, e := range m.Edits {
		if e.ID == "" {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest, "empty edit id")
		}
		if ed[e.ID] {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
				"duplicate edit id: "+e.ID)
		}
		ed[e.ID] = true
		if e.Duration < 0 {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
				"negative edit duration: "+e.ID)
		}
		if e.SourceID == "" {
			continue // empty edit is legal
		}
		if !ids[e.SourceID] {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
				"edit "+e.ID+" references unknown source: "+e.SourceID)
		}
		// Overflow check on the interval end.
		end, err := clock.Add(e.StartPts, e.Duration)
		if err != nil || end > math.MaxInt32 {
			return fault.New(fault.KindIllegalTimestamp, fault.PhaseManifest,
				"edit interval overflows timebase: "+e.ID)
		}
	}
	return nil
}

// ResolvePath joins the root directory with a source-relative path.
func (m *Manifest) ResolvePath(rel string) string {
	return filepath.Join(m.RootDir, filepath.Clean(rel))
}
