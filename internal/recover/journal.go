// Package recover persists per-variant processing progress.
//
// The journal is the resume contract. It binds:
//
//   - an input digest covering the master playlist, every media playlist and
//     every referenced segment file, so any input change invalidates resume;
//   - the list of already committed segments with their input/output hashes,
//     making repeated resumes idempotent (a committed segment is never
//     written twice).
//
// No wall-clock fields are stored: a full rerun over unchanged input produces
// a byte-identical journal and therefore identical output checksums.
package recover

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrInputChanged means the current input digest no longer matches the one
// the journal was created with; resume must be refused.
var ErrInputChanged = errors.New("recover: input changed since checkpoint, resume refused")

// ErrConflict means a segment is already committed with different content.
var ErrConflict = errors.New("recover: conflicting commit for the same variant/sequence")

// SegmentCommit records one finished segment.
type SegmentCommit struct {
	Variant   string `json:"variant"`
	Seq       int64  `json:"seq"`
	InputSHA  string `json:"input_sha256"`
	OutputURI string `json:"output_uri"`
	OutputSHA string `json:"output_sha256"`
	// EndTick is the segment end boundary on the shared clock.
	EndTick int64 `json:"end_tick"`
	// DurationTicks is the nominal EXTINF duration in shared ticks.
	DurationTicks int64 `json:"duration_ticks"`
	// Status mirrors the metadata verdict: ok, quarantined or skipped.
	Status string `json:"status"`
	// Reason explains a quarantine/skip decision for report reconstruction.
	Reason string `json:"reason,omitempty"`
}

// Journal is the on-disk checkpoint.
type Journal struct {
	// InputDigest is the sha256 over all input files in canonical order.
	InputDigest string `json:"input_digest"`
	// Interrupted marks a run that stopped before completion.
	Interrupted bool            `json:"interrupted"`
	Committed   []SegmentCommit `json:"committed"`
}

// StateDir / StatePath locate checkpoint state under a run root.
func StateDir(root string) string  { return filepath.Join(root, "state") }
func StatePath(root string) string { return filepath.Join(StateDir(root), "journal.json") }

// Load reads the journal; a missing checkpoint returns an empty journal.
func Load(root string) (*Journal, error) {
	data, err := os.ReadFile(StatePath(root))
	if errors.Is(err, os.ErrNotExist) {
		return &Journal{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("recover: read journal: %w", err)
	}
	var j Journal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("recover: parse journal: %w", err)
	}
	return &j, nil
}

// Save writes the journal atomically (temp file + rename).
func Save(root string, j *Journal) error {
	if err := os.MkdirAll(StateDir(root), 0o755); err != nil {
		return fmt.Errorf("recover: mkdir state: %w", err)
	}
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	tmp := StatePath(root) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("recover: write journal: %w", err)
	}
	if err := os.Rename(tmp, StatePath(root)); err != nil {
		return fmt.Errorf("recover: commit journal: %w", err)
	}
	return nil
}

// Bind stamps the input digest on a fresh journal. An existing non-empty
// journal is verified instead, and ErrInputChanged is returned on mismatch.
func (j *Journal) Bind(digest string) error {
	if j.InputDigest == "" && len(j.Committed) == 0 {
		j.InputDigest = digest
		return nil
	}
	if j.InputDigest != digest {
		return fmt.Errorf("%w: checkpoint=%s current=%s", ErrInputChanged, j.InputDigest, digest)
	}
	return nil
}

// key indexes committed segments.
func key(variant string, seq int64) string { return fmt.Sprintf("%s/%d", variant, seq) }

// index builds a lookup of committed segment keys.
func (j *Journal) index() map[string]int {
	m := make(map[string]int, len(j.Committed))
	for i, c := range j.Committed {
		m[key(c.Variant, c.Seq)] = i
	}
	return m
}

// IsCommitted reports whether a variant/sequence already has a checkpoint.
func (j *Journal) IsCommitted(variant string, seq int64) bool {
	_, ok := j.index()[key(variant, seq)]
	return ok
}

// MarkCommitted appends a finished segment. Re-marking the same key is a
// no-op when the record matches, and ErrConflict when it does not.
func (j *Journal) MarkCommitted(c SegmentCommit) error {
	if idx, ok := j.index()[key(c.Variant, c.Seq)]; ok {
		if j.Committed[idx] != c {
			return fmt.Errorf("%w: %s seq %d", ErrConflict, c.Variant, c.Seq)
		}
		return nil
	}
	j.Committed = append(j.Committed, c)
	return nil
}

// CommittedCount returns the number of checkpointed segments.
func (j *Journal) CommittedCount() int { return len(j.Committed) }

// LastSeq returns the highest committed sequence for a variant, or -1.
func (j *Journal) LastSeq(variant string) int64 {
	last := int64(-1)
	for _, c := range j.Committed {
		if c.Variant == variant && c.Seq > last {
			last = c.Seq
		}
	}
	return last
}
