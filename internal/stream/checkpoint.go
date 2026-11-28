package stream

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Checkpoint captures pipeline progress at a complete common cut boundary.
// Only committed cuts are checkpointed, so cancelling mid-segment never
// leaves a partial checkpoint behind.
type Checkpoint struct {
	CutIndex int      `json:"cut_index"` // next cut index to produce
	Hashes   []string `json:"hashes"`    // sha256 of committed segments, in commit order
}

// Store persists checkpoints atomically inside a directory.
type Store struct {
	dir  string
	name string
}

// NewStore builds a checkpoint store rooted at dir.
func NewStore(dir string) *Store {
	return &Store{dir: dir, name: "checkpoint.json"}
}

// Save writes the checkpoint via a temp file + rename so a crash mid-write
// keeps the previous complete checkpoint.
func (s *Store) Save(cp Checkpoint) error {
	data, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, s.name+".tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, s.name))
}

// Load reads the checkpoint, reporting false when none exists.
func (s *Store) Load() (Checkpoint, bool, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, s.name))
	if os.IsNotExist(err) {
		return Checkpoint{}, false, nil
	}
	if err != nil {
		return Checkpoint{}, false, err
	}
	var cp Checkpoint
	if err := json.Unmarshal(data, &cp); err != nil {
		return Checkpoint{}, false, err
	}
	return cp, true, nil
}
