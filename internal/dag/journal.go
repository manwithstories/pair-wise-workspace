// Package dag drives the processing pipeline as a dependency graph with
// bounded concurrency, retries and content-key idempotency persisted in a
// journal so interrupted batches can resume without duplicate outputs.
package dag

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"bcast/internal/fault"
)

// maxJournalEntries bounds the retry-cache size.
const maxJournalEntries = 1024

// Entry records the state of one content key.
type Entry struct {
	Done       bool   `json:"done"`
	OutputHash string `json:"output_hash,omitempty"`
	Checkpoint string `json:"checkpoint,omitempty"`
	Attempts   int    `json:"attempts"`
}

// Journal is a persisted idempotency log. All writes are atomic
// (write-temp-then-rename) so a crash cannot leave a half-written record
// that looks complete.
type Journal struct {
	path    string
	mu      sync.Mutex
	entries map[string]Entry
}

// OpenJournal loads (or creates) the journal inside dir.
func OpenJournal(dir string) (*Journal, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fault.Wrap(fault.KindIO, "dag", err, "journal dir")
	}
	j := &Journal{path: filepath.Join(dir, "journal.json"), entries: make(map[string]Entry)}
	b, err := os.ReadFile(j.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &j.entries); err != nil {
			return nil, fault.Wrap(fault.KindCorrupt, "dag", err, "journal unreadable")
		}
	case !os.IsNotExist(err):
		return nil, fault.Wrap(fault.KindIO, "dag", err, "journal read")
	}
	return j, nil
}

// Done reports whether key has completed, and its entry if so.
func (j *Journal) Done(key string) (Entry, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.entries[key]
	return e, ok && e.Done
}

// Mark records successful completion of key with its output hash. It
// reports whether the key was already done (a duplicate completion the
// caller should surface).
func (j *Journal) Mark(key, outputHash string, attempts int) (duplicate bool, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if e, ok := j.entries[key]; ok && e.Done {
		return true, nil
	}
	if len(j.entries) >= maxJournalEntries {
		return false, fault.New(fault.KindIO, "dag", -1, -1, "journal entry bound reached")
	}
	e := j.entries[key]
	e.Done, e.OutputHash, e.Attempts = true, outputHash, attempts
	e.Checkpoint = ""
	j.entries[key] = e
	return false, j.persistLocked()
}

// SetCheckpoint records a resumable breakpoint for an unfinished key.
func (j *Journal) SetCheckpoint(key, cp string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	e := j.entries[key]
	e.Checkpoint = cp
	j.entries[key] = e
	return j.persistLocked()
}

// Checkpoint returns the stored breakpoint for key, if any.
func (j *Journal) Checkpoint(key string) (string, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.entries[key]
	return e.Checkpoint, ok && e.Checkpoint != ""
}

// Entries returns a copy of all entries (for reporting).
func (j *Journal) Entries() map[string]Entry {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make(map[string]Entry, len(j.entries))
	for k, v := range j.entries {
		out[k] = v
	}
	return out
}

func (j *Journal) persistLocked() error {
	b, err := json.MarshalIndent(j.entries, "", "  ")
	if err != nil {
		return fault.Wrap(fault.KindIO, "dag", err, "journal encode")
	}
	tmp := fmt.Sprintf("%s.tmp.%d", j.path, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fault.Wrap(fault.KindIO, "dag", err, "journal write")
	}
	if err := os.Rename(tmp, j.path); err != nil {
		os.Remove(tmp)
		return fault.Wrap(fault.KindIO, "dag", err, "journal rename")
	}
	return nil
}
