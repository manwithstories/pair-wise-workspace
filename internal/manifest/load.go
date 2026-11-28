// Package manifest loads and validates the track declaration, including the
// timing anchors used to repair events onto the program timeline.
package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"metaflow/internal/model"
)

// InputType is the wire format family of a track.
type InputType string

const (
	TypeWebVTT   InputType = "webvtt"
	TypeChapters InputType = "chapters_jsonl"
	TypeID3      InputType = "id3"
	TypeEmsg     InputType = "emsg"
	TypeSEI      InputType = "sei"
)

// Known reports whether t is a supported input type.
func (t InputType) Known() bool {
	switch t {
	case TypeWebVTT, TypeChapters, TypeID3, TypeEmsg, TypeSEI:
		return true
	}
	return false
}

// Anchor pins a source tick to a program tick.
type Anchor struct {
	SourceTick  int64 `json:"source_tick"`
	ProgramTick int64 `json:"program_tick"`
}

// Track declares one input file and its clock relationship.
type Track struct {
	TrackID   int       `json:"track_id"`
	Type      InputType `json:"type"`
	Path      string    `json:"path"`
	Timescale uint32    `json:"timescale"`
	Anchors   []Anchor  `json:"anchors"`
}

// Manifest is the complete input declaration.
type Manifest struct {
	Version          int     `json:"version"`
	ProgramTimescale uint32  `json:"program_timescale"`
	Tracks           []Track `json:"tracks"`

	// Resolved is filled by Load: absolute path per track, same order.
	Resolved []string `json:"-"`
	// Dir is the manifest's directory, used to resolve relative paths.
	Dir string `json:"-"`
}

// File is a manifest plus its identity digests.
type File struct {
	Manifest *Manifest
	// Digest is the SHA-256 of the manifest bytes as read from disk.
	Digest string
	// Inputs maps track ID to the SHA-256 of the track file's bytes.
	Inputs map[int]string
}

// Load reads, decodes, validates and hashes a manifest and its inputs.
func Load(path string) (*File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, model.WrapError(0, model.StageManifest, model.CodeInputIO, "read manifest", err)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, model.WrapError(0, model.StageManifest, model.CodeInvalidManifest, "decode manifest", err)
	}
	m.Dir = filepath.Dir(path)
	if err := validate(&m); err != nil {
		return nil, err
	}
	f := &File{
		Manifest: &m,
		Digest:   hex.EncodeToString(sum(raw)),
		Inputs:   make(map[int]string, len(m.Tracks)),
	}
	for i, t := range m.Tracks {
		abs := filepath.Join(m.Dir, filepath.FromSlash(t.Path))
		m.Resolved[i] = abs
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, model.WrapError(t.TrackID, model.StageInput, model.CodeInputIO, "read track input", err)
		}
		f.Inputs[t.TrackID] = hex.EncodeToString(sum(data))
	}
	return f, nil
}

func sum(b []byte) []byte {
	h := sha256.Sum256(b)
	return h[:]
}

// TrackByID returns the track with the given ID.
func (m *Manifest) TrackByID(id int) (Track, bool) {
	for _, t := range m.Tracks {
		if t.TrackID == id {
			return t, true
		}
	}
	return Track{}, false
}

func validate(m *Manifest) error {
	if m.Version != 1 {
		return model.NewError(0, model.StageManifest, model.CodeInvalidManifest,
			fmt.Sprintf("unsupported manifest version %d", m.Version))
	}
	if m.ProgramTimescale == 0 {
		return model.NewError(0, model.StageManifest, model.CodeInvalidManifest, "program_timescale must be positive")
	}
	if len(m.Tracks) == 0 {
		return model.NewError(0, model.StageManifest, model.CodeInvalidManifest, "no tracks declared")
	}
	m.Resolved = make([]string, len(m.Tracks))
	seenID := map[int]bool{}
	seenPath := map[string]bool{}
	for i := range m.Tracks {
		t := &m.Tracks[i]
		if t.TrackID <= 0 {
			return model.NewError(t.TrackID, model.StageManifest, model.CodeInvalidManifest, "track_id must be positive")
		}
		if seenID[t.TrackID] {
			return model.NewError(t.TrackID, model.StageManifest, model.CodeInvalidManifest, "duplicate track_id")
		}
		seenID[t.TrackID] = true
		if !t.Type.Known() {
			return model.NewError(t.TrackID, model.StageManifest, model.CodeInvalidManifest,
				fmt.Sprintf("unknown input type %q", t.Type))
		}
		if t.Timescale == 0 {
			return model.NewError(t.TrackID, model.StageManifest, model.CodeInvalidManifest, "timescale must be positive")
		}
		if t.Path == "" {
			return model.NewError(t.TrackID, model.StageManifest, model.CodeInvalidManifest, "path is empty")
		}
		if filepath.IsAbs(t.Path) || strings.Contains(t.Path, "..") {
			return model.NewError(t.TrackID, model.StageManifest, model.CodeInvalidManifest,
				"path must be relative and stay inside the manifest directory")
		}
		clean := filepath.ToSlash(filepath.Clean(t.Path))
		if seenPath[clean] {
			return model.NewError(t.TrackID, model.StageManifest, model.CodeInvalidManifest, "duplicate input path")
		}
		seenPath[clean] = true
		if len(t.Anchors) < 2 {
			return model.NewError(t.TrackID, model.StageManifest, model.CodeInvalidManifest, "need at least two anchors")
		}
		for j := 1; j < len(t.Anchors); j++ {
			if t.Anchors[j].SourceTick <= t.Anchors[j-1].SourceTick {
				return model.NewError(t.TrackID, model.StageManifest, model.CodeAnchorOrder,
					fmt.Sprintf("anchor %d source_tick is not strictly increasing", j))
			}
			if t.Anchors[j].ProgramTick <= t.Anchors[j-1].ProgramTick {
				return model.NewError(t.TrackID, model.StageManifest, model.CodeAnchorOrder,
					fmt.Sprintf("anchor %d program_tick is not strictly increasing", j))
			}
		}
	}
	return nil
}

// jsonMarshal is a test seam kept next to the loader so fixtures and the
// loader always agree on the wire shape.
func jsonMarshal(m Manifest) ([]byte, error) { return json.MarshalIndent(m, "", "  ") }
