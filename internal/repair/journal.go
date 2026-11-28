package repair

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"archivist/internal/model"
)

// Journal stores certified window results so an interrupted run resumes from
// verified windows instead of redoing them. Same input + same digest reuses
// the stored result; changed input invalidates the entry.
type Journal struct {
	path    string
	entries map[string]WindowResult
	order   []string
}

// NewJournal opens an on-disk journal, creating it when absent.
func NewJournal(path string) (*Journal, error) {
	j := &Journal{path: path, entries: map[string]WindowResult{}}
	if path == "" {
		return j, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return j, nil
	}
	if err != nil {
		return nil, model.Wrap(model.CodeJournalCorrupt, "journal read", err)
	}
	if len(raw) > 0 {
		var snap struct {
			Entries []WindowResult `json:"entries"`
		}
		if err := json.Unmarshal(raw, &snap); err != nil {
			return nil, model.Wrap(model.CodeJournalCorrupt, "journal parse", err)
		}
		for _, e := range snap.Entries {
			j.entries[e.Key] = e
			j.order = append(j.order, e.Key)
		}
	}
	return j, nil
}

// Lookup returns a stored result only when the input digest still matches.
func (j *Journal) Lookup(key, digest string) (*WindowResult, bool) {
	e, ok := j.entries[key]
	if !ok || e.InputDigest != digest {
		return nil, false
	}
	return &e, true
}

// Record stores a window result and, when backed by a file, atomically flushes.
func (j *Journal) Record(r WindowResult) error {
	if _, ok := j.entries[r.Key]; !ok {
		j.order = append(j.order, r.Key)
	}
	j.entries[r.Key] = r
	return j.flush()
}

func (j *Journal) flush() error {
	if j.path == "" {
		return nil
	}
	snap := struct {
		Entries []WindowResult `json:"entries"`
	}{Entries: make([]WindowResult, 0, len(j.order))}
	for _, k := range j.order {
		snap.Entries = append(snap.Entries, j.entries[k])
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(j.path), 0o755); err != nil {
		return err
	}
	tmp := j.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, j.path)
}

// Len is the number of recorded windows (diagnostics/tests).
func (j *Journal) Len() int { return len(j.entries) }
