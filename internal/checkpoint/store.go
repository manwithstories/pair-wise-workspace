// Package checkpoint persists incremental pipeline state so an interrupted
// run resumes from the last verified stage rather than restarting. Writes
// are atomic (temp file + fsync + rename), and a corrupt file is quarantined
// and reported instead of silently trusted.
package checkpoint

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"mediasync/internal/model"
)

// StageStatus values.
const (
	StatusPending   = "pending"
	StatusVerified  = "verified"
	StatusRunning   = "running"
	StatusFailed    = "failed"
)

// SchemaVersion changes with the on-disk format.
const SchemaVersion = 1

// Stage records the state of one pipeline phase.
type Stage struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	OutputHash string `json:"output_hash,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
}

// Checkpoint is the full resumable state document.
type Checkpoint struct {
	Schema      int               `json:"schema"`
	RunID       string            `json:"run_id"`
	InputHash   string            `json:"input_hash"`
	ParamsHash  string            `json:"params_hash"`
	Stages      map[string]*Stage `json:"stages"`
	LastVerified string           `json:"last_verified"`
	InterruptAt  string           `json:"interrupt_at,omitempty"`
}

// Store manages a single checkpoint file.
type Store struct {
	path string
}

// New creates a store bound to path.
func New(path string) *Store {
	return &Store{path: path}
}

// Load reads and validates the checkpoint. A missing file returns
// (nil, nil) so a fresh run starts cleanly. A corrupt file is quarantined
// and returned as a structured ErrCodeCheckpoint error.
func (s *Store) Load() (*Checkpoint, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cp Checkpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		s.quarantine(raw)
		return nil, model.NewError(model.ErrCodeCheckpoint, s.path, "",
			"checkpoint unreadable: "+err.Error())
	}
	if cp.Schema != SchemaVersion || cp.Stages == nil {
		s.quarantine(raw)
		return nil, model.NewError(model.ErrCodeCheckpoint, s.path, "",
			"checkpoint schema invalid")
	}
	return &cp, nil
}

// Save writes the checkpoint atomically.
func (s *Store) Save(cp *Checkpoint) error {
	cp.Schema = SchemaVersion
	raw, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}

// MarkStage sets a stage status and advances LastVerified when a stage
// becomes verified. It keeps the document internally consistent.
func (cp *Checkpoint) MarkStage(name, status, outputHash string, at int64) {
	st, ok := cp.Stages[name]
	if !ok {
		st = &Stage{Name: name}
		cp.Stages[name] = st
	}
	st.Status = status
	st.OutputHash = outputHash
	st.UpdatedAt = at
	if status == StatusVerified {
		cp.LastVerified = name
	}
}

// IsVerified reports whether a stage completed verification.
func (cp *Checkpoint) IsVerified(name string) bool {
	st, ok := cp.Stages[name]
	return ok && st.Status == StatusVerified
}

// VerifiedStages returns the ordered list of stage names that are verified,
// following the supplied canonical stage order.
func (cp *Checkpoint) VerifiedStages(order []string) []string {
	out := make([]string, 0, len(cp.Stages))
	for _, name := range order {
		if cp.IsVerified(name) {
			out = append(out, name)
		}
	}
	return out
}

// Rollback moves every stage at or after the named stage back to pending,
// returning the document to the nearest fully trusted prefix.
func (cp *Checkpoint) Rollback(fromStage string, order []string) {
	cut := len(order)
	for i, name := range order {
		if name == fromStage {
			cut = i
			break
		}
	}
	cp.LastVerified = ""
	for i, name := range order {
		if i < cut {
			if cp.IsVerified(name) {
				cp.LastVerified = name
			}
			continue
		}
		if st, ok := cp.Stages[name]; ok {
			st.Status = StatusPending
			st.OutputHash = ""
		}
	}
}

func (s *Store) quarantine(raw []byte) {
	_ = os.WriteFile(s.path+".bad", raw, 0o600)
	_ = os.Remove(s.path)
}
