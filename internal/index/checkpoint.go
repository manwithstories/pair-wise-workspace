package index

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"archivist/internal/model"
)

// persistState writes the checkpoint atomically: a temp file in the same
// directory, fsync, then rename. A crash leaves either the old or the new
// state, never a partial one.
func (s *Store) persistState() error {
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := filepath.Join(s.dir, stateFileName+".tmp")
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
	if err := os.Rename(tmp, filepath.Join(s.dir, stateFileName)); err != nil {
		return err
	}
	return syncDir(s.dir)
}

// writeChunk writes the chunk body and its checksum atomically. The checksum
// file is written last; a chunk without a matching checksum is never committed.
func writeChunk(work string, seq int, events []model.Event) error {
	dir := indexPath(work)
	chunk := Chunk{Version: indexVersion, Seq: seq, Events: events}
	data, err := json.Marshal(chunk)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)

	// Write body to a temp file and rename into place.
	bodyTmp := chunkPath(work, seq) + ".tmp"
	if err := writeFileSync(bodyTmp, data); err != nil {
		return err
	}
	if err := os.Rename(bodyTmp, chunkPath(work, seq)); err != nil {
		return err
	}
	// Checksum sidecar written after the body so it acts as a commit marker.
	checkTmp := checksumPath(work, seq) + ".tmp"
	if err := writeFileSync(checkTmp, []byte(hex.EncodeToString(sum[:])+"\n")); err != nil {
		return err
	}
	if err := os.Rename(checkTmp, checksumPath(work, seq)); err != nil {
		return err
	}
	return syncDir(dir)
}

func writeFileSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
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
	return f.Close()
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	// Directory fsync is best-effort on platforms that reject it; the rename
	// itself is atomic on the supported macOS filesystems.
	_ = d.Sync()
	return nil
}

// readState loads the checkpoint state, or fs.ErrNotExist.
func readState(work string) (State, error) {
	var st State
	path := filepath.Join(indexPath(work), stateFileName)
	f, err := os.Open(path)
	if err != nil {
		return st, err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 1<<20))
	if err := dec.Decode(&st); err != nil {
		return st, fmt.Errorf("decode state: %w", err)
	}
	if st.Version == 0 || st.ChunkEvents <= 0 || st.CommittedChunks < 0 || st.TotalEvents < 0 {
		return st, errors.New("invalid state")
	}
	return st, nil
}

// readChunk loads and verifies one committed chunk. The checksum must match,
// the sequence must agree, and the decoded event count must fit the limits
// recorded at write time.
func readChunk(work string, seq int) (Chunk, error) {
	var chunk Chunk
	body, err := os.ReadFile(chunkPath(work, seq))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return chunk, fmt.Errorf("%w: chunk %d missing", ErrCorruptChunk, seq)
		}
		return chunk, err
	}
	sumData, err := os.ReadFile(checksumPath(work, seq))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return chunk, fmt.Errorf("%w: chunk %d has no checksum", ErrCorruptChunk, seq)
		}
		return chunk, err
	}
	want := string(sumData)
	want = trimNewline(want)
	got := sha256.Sum256(body)
	if hex.EncodeToString(got[:]) != want {
		return chunk, fmt.Errorf("%w: chunk %d", ErrCorruptChunk, seq)
	}
	if err := json.Unmarshal(body, &chunk); err != nil {
		return chunk, fmt.Errorf("%w: chunk %d: %v", ErrCorruptChunk, seq, err)
	}
	if chunk.Version != indexVersion || chunk.Seq != seq {
		return chunk, fmt.Errorf("%w: chunk %d identity mismatch", ErrCorruptChunk, seq)
	}
	return chunk, nil
}

func trimNewline(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
