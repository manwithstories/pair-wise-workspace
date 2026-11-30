// Package checkpoint persists recovered media in chunks with atomic
// commits: each chunk writes data + checksum + index to temporary files
// first, then renames. Interrupted runs resume by verifying the input
// fingerprint and every committed chunk.
package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// MaxChunkBytes bounds a single chunk to avoid unbounded growth.
const MaxChunkBytes = 32 << 20

// ChunkRecord describes one committed chunk in the local index.
type ChunkRecord struct {
	Index    int    `json:"index"`
	File     string `json:"file"`
	SHA256   string `json:"sha256"`
	Bytes    int64  `json:"bytes"`
	FirstSeq uint64 `json:"first_seq"`
	LastSeq  uint64 `json:"last_seq"`
}

// Index is the durable manifest for a restore run.
type Index struct {
	InputSHA256 string        `json:"input_sha256"`
	Chunks      []ChunkRecord `json:"chunks"`
}

// Writer commits chunks under a checkpoint directory.
type Writer struct {
	dir           string
	idx           Index
	maxChunkBytes int64
}

// Open creates or loads the checkpoint directory. Leftover temporary
// files from an interrupted commit are ignored (and removed).
func Open(dir, inputSHA string, maxChunkBytes int64) (*Writer, error) {
	if maxChunkBytes <= 0 {
		maxChunkBytes = MaxChunkBytes
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	w := &Writer{dir: dir, maxChunkBytes: maxChunkBytes}
	w.idx.InputSHA256 = inputSHA
	// clean interrupted commits
	tmp, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	for _, f := range tmp {
		os.Remove(f)
	}
	data, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err == nil {
		var idx Index
		if json.Unmarshal(data, &idx) == nil {
			w.idx = idx
		}
	}
	return w, nil
}

// Index returns the current in-memory manifest.
func (w *Writer) Index() Index { return w.idx }

// NextChunk returns the index the next committed chunk will have.
func (w *Writer) NextChunk() int { return len(w.idx.Chunks) }

// VerifyResume checks that the run's input fingerprint matches the
// persisted one and that every committed chunk file still matches its
// recorded checksum. It reports whether resume is consistent.
func (w *Writer) VerifyResume(inputSHA string) (bool, error) {
	if w.idx.InputSHA256 != inputSHA {
		return false, fmt.Errorf("input fingerprint mismatch: index=%s run=%s",
			w.idx.InputSHA256, inputSHA)
	}
	for _, c := range w.idx.Chunks {
		data, err := os.ReadFile(filepath.Join(w.dir, c.File))
		if err != nil {
			return false, fmt.Errorf("chunk %d unreadable: %w", c.Index, err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != c.SHA256 {
			return false, fmt.Errorf("chunk %d checksum mismatch", c.Index)
		}
	}
	return true, nil
}

// CommitChunk writes data as the next chunk: temporary file, fsync,
// atomic rename, then the same dance for the updated index.
func (w *Writer) CommitChunk(data []byte, firstSeq, lastSeq uint64) (ChunkRecord, error) {
	if int64(len(data)) > w.maxChunkBytes {
		return ChunkRecord{}, fmt.Errorf("chunk exceeds %d byte limit", w.maxChunkBytes)
	}
	n := len(w.idx.Chunks)
	name := fmt.Sprintf("chunk-%06d.bin", n)
	sum := sha256.Sum256(data)
	rec := ChunkRecord{
		Index:    n,
		File:     name,
		SHA256:   hex.EncodeToString(sum[:]),
		Bytes:    int64(len(data)),
		FirstSeq: firstSeq,
		LastSeq:  lastSeq,
	}
	if err := atomicWrite(w.dir, name, data); err != nil {
		return ChunkRecord{}, err
	}
	w.idx.Chunks = append(w.idx.Chunks, rec)
	manifest, err := json.MarshalIndent(w.idx, "", "  ")
	if err != nil {
		return ChunkRecord{}, err
	}
	if err := atomicWrite(w.dir, "index.json", manifest); err != nil {
		return ChunkRecord{}, err
	}
	return rec, nil
}

// atomicWrite writes name.tmp, fsyncs, then renames into place.
func atomicWrite(dir, name string, data []byte) error {
	tmp := filepath.Join(dir, name+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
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
	return os.Rename(tmp, filepath.Join(dir, name))
}

// Digest returns a stable SHA-256 over the canonical manifest: identical
// runs produce identical digests regardless of map or file ordering.
func (w *Writer) Digest() string {
	h := sha256.New()
	h.Write([]byte(w.idx.InputSHA256))
	chunks := append([]ChunkRecord(nil), w.idx.Chunks...)
	sort.Slice(chunks, func(i, j int) bool { return chunks[i].Index < chunks[j].Index })
	for _, c := range chunks {
		fmt.Fprintf(h, "%d|%s|%s|%d|%d|%d\n", c.Index, c.File, c.SHA256, c.Bytes, c.FirstSeq, c.LastSeq)
	}
	return hex.EncodeToString(h.Sum(nil))
}
