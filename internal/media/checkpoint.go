package media

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
)

// CheckpointState is the durable, atomically committed resume record. It
// captures exactly which segments have been committed, the pipeline time
// base and the input digests they were derived from.
type CheckpointState struct {
	SchemaVersion int            `json:"schema_version"`
	TimeBaseUs    int64          `json:"time_base_us"`
	InputDigests  []SourceDigest `json:"input_digests"`
	// CommittedIDs are segment IDs already safely written to the manifest,
	// stored sorted so repeated runs serialize byte-identically.
	CommittedIDs []string `json:"committed_ids"`
	// CommittedLines holds the full report rows for every committed segment
	// so an interrupted run can rebuild the manifest exactly on resume.
	CommittedLines []ReportLine `json:"committed_lines"`
	// ManifestChecksum is the sha256 of the last fully committed manifest.
	ManifestChecksum string `json:"manifest_checksum"`
	// Checksum authenticates this checkpoint against on-disk tampering.
	Checksum string `json:"checksum"`
}

// Checkpoint persists resume state with atomic tmp-file + rename semantics.
type Checkpoint struct {
	path string
}

// NewCheckpoint binds a checkpoint file location (it need not exist yet).
func NewCheckpoint(dir string) *Checkpoint {
	return &Checkpoint{path: filepath.Join(dir, "checkpoint.json")}
}

// Exists reports whether a readable checkpoint is present.
func (c *Checkpoint) Exists() bool {
	_, err := os.Stat(c.path)
	return err == nil
}

// stateBytes renders the state without its own checksum field, in a
// canonical form, so integrity verification is stable across processes.
func stateBytes(s CheckpointState) ([]byte, error) {
	cp := s
	cp.Checksum = ""
	return json.MarshalIndent(cp, "", "  ")
}

func computeStateChecksum(s CheckpointState) (string, error) {
	b, err := stateBytes(s)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Commit atomically writes a state. Callers pass the state without a
// checksum; the method computes and embeds it.
func (c *Checkpoint) Commit(s CheckpointState) error {
	sort.Strings(s.CommittedIDs)
	sum, err := computeStateChecksum(s)
	if err != nil {
		return WrapError(StageCheckpoint, KindUnrecoverable, "checkpoint checksum", err)
	}
	s.Checksum = sum
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return WrapError(StageCheckpoint, KindUnrecoverable, "marshal checkpoint", err)
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return WrapError(StageCheckpoint, KindUnrecoverable, "checkpoint dir", err)
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return WrapError(StageCheckpoint, KindUnrecoverable, "write checkpoint", err)
	}
	if err := os.Rename(tmp, c.path); err != nil {
		return WrapError(StageCheckpoint, KindUnrecoverable, "commit checkpoint", err)
	}
	return nil
}

// Load reads and verifies a checkpoint. A missing file returns (nil, nil).
// A tampered or digest-mismatching file returns a source-mismatch error so
// the pipeline can refuse to resume rather than trust corrupt state.
func (c *Checkpoint) Load() (*CheckpointState, error) {
	raw, err := os.ReadFile(c.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, WrapError(StageCheckpoint, KindUnrecoverable, "read checkpoint", err)
	}
	var s CheckpointState
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, WrapError(StageCheckpoint, KindSourceMismatch,
			"checkpoint is not valid JSON", err)
	}
	want, err := computeStateChecksum(s)
	if err != nil {
		return nil, WrapError(StageCheckpoint, KindUnrecoverable, "recompute checksum", err)
	}
	if want != s.Checksum {
		return nil, NewError(StageCheckpoint, KindSourceMismatch,
			"checkpoint checksum mismatch: state was tampered or truncated")
	}
	return &s, nil
}

// IsCommitted reports whether a segment ID is already durably committed.
func (s *CheckpointState) IsCommitted(id string) bool {
	i := sort.SearchStrings(s.CommittedIDs, id)
	return i < len(s.CommittedIDs) && s.CommittedIDs[i] == id
}

// MarkCommitted returns a new sorted committed-ID slice including id.
func (s *CheckpointState) MarkCommitted(id string) []string {
	if s.IsCommitted(id) {
		return s.CommittedIDs
	}
	out := append(append([]string(nil), s.CommittedIDs...), id)
	sort.Strings(out)
	return out
}

// InputsMatch verifies that the current input digests equal those recorded
// in the checkpoint; any difference invalidates the resume record. Only the
// stable source identity (path, byte digest, size) is compared — the
// normalization key is a derived field validated separately by the cache.
func (s *CheckpointState) InputsMatch(current []SourceDigest) bool {
	key := func(d SourceDigest) struct {
		path string
		sha  string
		size int64
	} {
		return struct {
			path string
			sha  string
			size int64
		}{d.Path, d.SHA256, d.Size}
	}
	if len(s.InputDigests) != len(current) {
		return false
	}
	a := append([]SourceDigest(nil), s.InputDigests...)
	b := append([]SourceDigest(nil), current...)
	sort.Slice(a, func(i, j int) bool { return a[i].Path < a[j].Path })
	sort.Slice(b, func(i, j int) bool { return b[i].Path < b[j].Path })
	for i := range a {
		if key(a[i]) != key(b[i]) {
			return false
		}
	}
	return true
}
