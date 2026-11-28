// Package store implements the local chunked index store: atomic chunk
// commits, per-chunk checksums and a checkpoint journal used for
// crash-safe resume. All data stays in local files; no database.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ChunkStore manages chunk files inside one directory. A chunk file is
// payload followed by the 32-byte SHA-256 of the payload, written to a
// temporary name, fsynced and renamed into place.
type ChunkStore struct {
	Dir string
}

// NewChunkStore creates the directory if needed.
func NewChunkStore(dir string) (*ChunkStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &ChunkStore{Dir: dir}, nil
}

// DigestOf returns the SHA-256 hex digest of payload, matching the
// digest recorded for committed chunks.
func DigestOf(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// ChunkPath returns the committed path of chunk no.
func (s *ChunkStore) ChunkPath(no int) string {
	return filepath.Join(s.Dir, fmt.Sprintf("chunk_%05d", no))
}

// WriteChunk atomically commits payload as chunk no and returns its
// SHA-256 hex digest. The file is complete on disk before it is
// visible under its final name.
func (s *ChunkStore) WriteChunk(no int, payload []byte) (string, error) {
	sum := sha256.Sum256(payload)
	tmp := s.ChunkPath(no) + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(payload); err != nil {
		f.Close()
		return "", err
	}
	if _, err := f.Write(sum[:]); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, s.ChunkPath(no)); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum[:]), nil
}

// ReadChunk loads chunk no and verifies its trailing checksum.
func (s *ChunkStore) ReadChunk(no int) ([]byte, string, error) {
	raw, err := os.ReadFile(s.ChunkPath(no))
	if err != nil {
		return nil, "", err
	}
	if len(raw) < sha256.Size {
		return nil, "", fmt.Errorf("chunk %d too short: %d bytes", no, len(raw))
	}
	payload, trailer := raw[:len(raw)-sha256.Size], raw[len(raw)-sha256.Size:]
	sum := sha256.Sum256(payload)
	if hex.EncodeToString(sum[:]) != hex.EncodeToString(trailer) {
		return nil, "", fmt.Errorf("chunk %d checksum mismatch", no)
	}
	return payload, hex.EncodeToString(sum[:]), nil
}

// ListChunks returns the committed chunk numbers in ascending order.
func (s *ChunkStore) ListChunks() ([]int, error) {
	ents, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, e := range ents {
		name := e.Name()
		if !strings.HasPrefix(name, "chunk_") || strings.HasSuffix(name, ".tmp") {
			continue
		}
		no, err := strconv.Atoi(strings.TrimPrefix(name, "chunk_"))
		if err != nil {
			continue
		}
		out = append(out, no)
	}
	sort.Ints(out)
	return out, nil
}

// RemoveChunksFrom deletes every chunk with number >= from plus any
// stale temporary files: rollback of incomplete commits.
func (s *ChunkStore) RemoveChunksFrom(from int) error {
	nos, err := s.ListChunks()
	if err != nil {
		return err
	}
	for _, no := range nos {
		if no >= from {
			if err := os.Remove(s.ChunkPath(no)); err != nil {
				return err
			}
		}
	}
	tmps, _ := filepath.Glob(filepath.Join(s.Dir, "*.tmp"))
	for _, t := range tmps {
		if err := os.Remove(t); err != nil {
			return err
		}
	}
	return nil
}
