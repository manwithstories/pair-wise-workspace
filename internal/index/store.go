// Package index persists scan results and runner progress. The index records
// an input digest so that any manifest or segment change invalidates prior
// progress; unchanged inputs resume by redoing only unfinished segments.
package index

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"pairflow/internal/manifest"
	"pairflow/internal/model"
)

// SchemaVersion is bumped whenever the on-disk Index layout changes.
const SchemaVersion = 1

// ParserVersion identifies the parser logic that produced an index. Bump it
// when parsing semantics change even if the schema stays the same.
const ParserVersion = "pairflow-parser-1"

// ErrStale means the stored digest no longer matches the current inputs.
var ErrStale = errors.New("index stale: input digest changed")

// SegmentRecord is the indexed state of one manifest segment.
type SegmentRecord struct {
	Index           int             `json:"index"`
	URI             string          `json:"uri"`
	AbsPath         string          `json:"abs_path"`
	Sequence        int64           `json:"sequence"`
	DurationSeconds float64         `json:"duration_seconds"`
	InitPath        string          `json:"init_path,omitempty"`
	Discontinuity   bool            `json:"discontinuity,omitempty"`
	SizeBytes       int64           `json:"size_bytes"`
	Sha256          string          `json:"sha256,omitempty"`
	State           model.SegmentState `json:"state"`
	Packets         int             `json:"packets,omitempty"`
	FirstPTS        int64           `json:"first_pts"`
	LastPTS         int64           `json:"last_pts"`
	KeyframeCount   int             `json:"keyframe_count,omitempty"`
	P95GapMillis    int64           `json:"p95_gap_ms,omitempty"`
	MeasuredMillis  int64           `json:"measured_ms,omitempty"`
	TimelineStartMs int64           `json:"timeline_start_ms,omitempty"`
	Issues          []model.Issue   `json:"issues,omitempty"`
}

// Index is the complete persisted scan/run state.
type Index struct {
	SchemaVersion int             `json:"schema_version"`
	ParserVersion string          `json:"parser_version"`
	Kind          string          `json:"kind"`
	Source        string          `json:"source"`
	Root          string          `json:"root"`
	InputDigest   string          `json:"input_digest"`
	Segments      []SegmentRecord `json:"segments"`
	Issues        []model.Issue   `json:"issues,omitempty"`
	DriftPPM      int64           `json:"drift_ppm,omitempty"`
	// Completed is the count of segments in StateDone; used for resume.
	Completed int `json:"completed"`
}

// FromManifest builds a fresh index skeleton from a parsed manifest and
// computes the input digest over every referenced file.
func FromManifest(m *manifest.Manifest) (*Index, error) {
	idx := &Index{
		SchemaVersion: SchemaVersion,
		ParserVersion: ParserVersion,
		Kind:          m.Kind,
		Source:        m.Source,
		Root:          m.Root,
	}
	for _, seg := range m.Segments {
		idx.Segments = append(idx.Segments, SegmentRecord{
			Index:           seg.Index,
			URI:             seg.URI,
			AbsPath:         seg.AbsPath,
			Sequence:        seg.Sequence,
			DurationSeconds: seg.DurationSeconds,
			InitPath:        seg.InitPath,
			Discontinuity:   seg.Discontinuity,
			SizeBytes:       seg.SizeBytes,
			FirstPTS:        -1,
			State:           model.StatePending,
		})
	}
	digest, err := ComputeDigest(m)
	if err != nil {
		return nil, err
	}
	idx.InputDigest = digest
	return idx, nil
}

// ComputeDigest hashes the manifest bytes plus, for every existing referenced
// file, its path, size and content hash. Missing files are recorded by path
// and sentinel size so deletion also changes the digest.
func ComputeDigest(m *manifest.Manifest) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "kind=%s\n", m.Kind)
	manifestBytes, err := os.ReadFile(m.Source)
	if err != nil {
		return "", err
	}
	h.Write(manifestBytes)
	for _, seg := range m.Segments {
		fmt.Fprintf(h, "seg:%s:seq=%d:dur=%g\n", seg.URI, seg.Sequence, seg.DurationSeconds)
		if seg.InitPath != "" {
			if err := hashFile(h, seg.InitPath); err != nil {
				return "", err
			}
		}
		if seg.AbsPath == "" {
			fmt.Fprintf(h, "file:%s:MISSING\n", seg.URI)
			continue
		}
		if err := hashFile(h, seg.AbsPath); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashFile(h io.Writer, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			_, err = fmt.Fprintf(h, "file:%s:MISSING\n", path)
			return err
		}
		return err
	}
	fmt.Fprintf(h, "file:%s:size=%d\n", path, info.Size())
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	return nil
}

// Validate checks schema, parser and digest against the current manifest,
// returning ErrStale when any input changed.
func (idx *Index) Validate(m *manifest.Manifest) error {
	if idx.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: schema %d != %d", ErrStale, idx.SchemaVersion, SchemaVersion)
	}
	if idx.ParserVersion != ParserVersion {
		return fmt.Errorf("%w: parser %s != %s", ErrStale, idx.ParserVersion, ParserVersion)
	}
	if len(idx.Segments) != len(m.Segments) {
		return fmt.Errorf("%w: segment count changed", ErrStale)
	}
	current, err := ComputeDigest(m)
	if err != nil {
		return err
	}
	if current != idx.InputDigest {
		return ErrStale
	}
	return nil
}

// Save writes the index atomically: temp file in the same directory, fsync,
// then rename. A crash therefore leaves either the old or the new file, never
// a half-written index that could be mistaken for complete progress.
func (idx *Index) Save(path string) error {
	idx.Completed = 0
	for i := range idx.Segments {
		if idx.Segments[i].State == model.StateDone {
			idx.Completed++
		}
	}
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".index-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

// Load reads and decodes an index file.
func Load(path string) (*Index, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var idx Index
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, err
	}
	return &idx, nil
}
