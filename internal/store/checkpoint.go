package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Checkpoint journals the committed prefix of the chunked index. The
// checkpoint only advances after the chunk data and its checksum are
// fully on disk.
type Checkpoint struct {
	InputSHA256  string   `json:"input_sha256"`
	ConfigSHA256 string   `json:"config_sha256"`
	Chunks       []string `json:"chunks"` // SHA-256 per chunk, index = chunk number
}

// Committed returns the number of committed chunks.
func (c *Checkpoint) Committed() int { return len(c.Chunks) }

func checkpointPath(dir string) string { return filepath.Join(dir, "checkpoint.json") }

// LoadCheckpoint reads the checkpoint of dir. A missing checkpoint is
// not an error: it returns (nil, nil).
func LoadCheckpoint(dir string) (*Checkpoint, error) {
	raw, err := os.ReadFile(checkpointPath(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c Checkpoint
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("checkpoint corrupt: %w", err)
	}
	return &c, nil
}

// Save atomically replaces the checkpoint (tmp file, fsync, rename).
func (c *Checkpoint) Save(dir string) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := checkpointPath(dir) + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, checkpointPath(dir))
}

// VerifyCommitted re-reads every committed chunk and returns the number
// of the first chunk whose checksum does not match the checkpoint, or
// -1 if all are intact.
func (c *Checkpoint) VerifyCommitted(s *ChunkStore) (badChunk int, err error) {
	for no, want := range c.Chunks {
		_, got, err := s.ReadChunk(no)
		if err != nil {
			return no, fmt.Errorf("chunk %d: %w", no, err)
		}
		if got != want {
			return no, fmt.Errorf("chunk %d: checkpoint digest %s != file digest %s", no, want, got)
		}
	}
	return -1, nil
}
