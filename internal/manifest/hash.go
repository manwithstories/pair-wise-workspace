// Package manifest records the inputs, outputs and validation results of one
// pipeline run. Every hash is computed over a canonical, sorted encoding so
// repeated runs over identical inputs produce identical manifests.
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
)

// Entry describes one hashed artifact.
type Entry struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"` // "input" or "output"
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// DriftRecord mirrors clock.DriftSegment without an import cycle.
type DriftRecord struct {
	StartTick  int64  `json:"start_tick"`
	EndTick    int64  `json:"end_tick"`
	PPMActual  int64  `json:"ppm_actual"`
	PPMApplied int64  `json:"ppm_applied"`
	TickOffset int64  `json:"tick_offset"`
	Reason     string `json:"reason"`
}

// GapRecord describes an unrecovered hole.
type GapRecord struct {
	PID     uint16 `json:"pid"`
	Missing int    `json:"missing"`
	First   uint32 `json:"first"`
	Last    uint32 `json:"last"`
}

// Manifest is the complete, serialisable run record.
type Manifest struct {
	Version    int           `json:"version"`
	Command    string        `json:"command"`
	Seed       int64         `json:"seed"`
	Inputs     []Entry       `json:"inputs"`
	Outputs    []Entry       `json:"outputs"`
	InputHash  string        `json:"input_sha256"`
	OutputHash string        `json:"output_sha256"`
	Subtitles  []CueRecord   `json:"subtitles,omitempty"`
	Drift      []DriftRecord `json:"drift,omitempty"`
	Gaps       []GapRecord   `json:"gaps,omitempty"`
	Notes      []string      `json:"notes,omitempty"`
}

// CueRecord is a normalised subtitle cue in the output timeline.
type CueRecord struct {
	Index    int   `json:"index"`
	Start    int64 `json:"start_tick"`
	End      int64 `json:"end_tick"`
	Aligned  int64 `json:"aligned_start_tick"`
	ErrorPPM int64 `json:"align_error_ppm"`
}

// New returns an empty manifest.
func New(command string, seed int64) *Manifest {
	return &Manifest{Version: 1, Command: command, Seed: seed}
}

// AddInput records and hashes an input byte slice.
func (m *Manifest) AddInput(name string, data []byte) {
	m.Inputs = append(m.Inputs, Entry{Name: name, Kind: "input", Bytes: int64(len(data)), SHA256: HashBytes(data)})
	sortEntries(m.Inputs)
	m.InputHash = combine(m.Inputs)
}

// AddOutput records an output path and its digest.
func (m *Manifest) AddOutput(name string, data []byte) {
	m.Outputs = append(m.Outputs, Entry{Name: name, Kind: "output", Bytes: int64(len(data)), SHA256: HashBytes(data)})
	sortEntries(m.Outputs)
	m.OutputHash = combine(m.Outputs)
}

// AddOutputFile hashes a file on disk without loading it into memory.
func (m *Manifest) AddOutputFile(name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("manifest: opening %s: %w", path, err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return fmt.Errorf("manifest: hashing %s: %w", path, err)
	}
	m.Outputs = append(m.Outputs, Entry{Name: name, Kind: "output", Bytes: n, SHA256: hex.EncodeToString(h.Sum(nil))})
	sortEntries(m.Outputs)
	m.OutputHash = combine(m.Outputs)
	return nil
}

// Note appends a human-readable note (used for explicit unrecoverable faults).
func (m *Manifest) Note(format string, args ...any) {
	m.Notes = append(m.Notes, fmt.Sprintf(format, args...))
}

// JSON serialises the manifest deterministically.
func (m *Manifest) JSON() ([]byte, error) {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// WriteFile writes the manifest next to the outputs.
func (m *Manifest) WriteFile(dir, name string) (string, error) {
	data, err := m.JSON()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// HashBytes returns the hex SHA-256 of data.
func HashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// HashReader returns the hex SHA-256 and byte count of r.
func HashReader(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func sortEntries(es []Entry) {
	sort.Slice(es, func(i, j int) bool {
		if es[i].Name == es[j].Name {
			return es[i].Kind < es[j].Kind
		}
		return es[i].Name < es[j].Name
	})
}

// combine hashes the canonical entry list into one digest.
func combine(es []Entry) string {
	h := sha256.New()
	writeCanonical(h, es)
	return hex.EncodeToString(h.Sum(nil))
}

func writeCanonical(h hash.Hash, es []Entry) {
	for _, e := range es {
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00%s\n", e.Kind, e.Name, e.Bytes, e.SHA256)
	}
}
