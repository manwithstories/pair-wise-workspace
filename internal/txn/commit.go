package txn

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"os"
	"path/filepath"

	"mediad/internal/fault"
)

func journalError(msg string) error {
	return fault.New(fault.KindJournalChecksum, fault.PhaseJournal, msg)
}

func diskError(msg string) error {
	return fault.New(fault.KindDiskWrite, fault.PhaseCommit, msg)
}

// OutputWriter stages a stage result into a hidden temporary file and only
// publishes it to its final name through an atomic rename after the hash
// and boundary have been verified and journaled. Unvalidated committed
// output can therefore never be overwritten.
type OutputWriter struct {
	dir     string
	final   string
	tmp     *os.File
	tmpPath string
	hasher  hash.Hash
	bytes   int64
}

// NewOutputWriter creates a staging file inside workDir.
func NewOutputWriter(workDir, finalName string) (*OutputWriter, error) {
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, diskError(err.Error())
	}
	tmpPath := filepath.Join(workDir, "."+finalName+".tmp")
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, diskError(err.Error())
	}
	h := sha256.New()
	return &OutputWriter{
		dir: workDir, final: filepath.Join(workDir, finalName),
		tmp: f, tmpPath: tmpPath, hasher: h,
	}, nil
}

// Write appends data while accumulating the checksum and byte count.
func (w *OutputWriter) Write(p []byte) (int, error) {
	n, err := w.tmp.Write(p)
	w.bytes += int64(n)
	w.hasher.Write(p[:n])
	if err != nil {
		return n, diskError(err.Error())
	}
	return n, nil
}

// Hash returns the running SHA-256 as hex.
func (w *OutputWriter) Hash() string {
	return hex.EncodeToString(w.hasher.Sum(nil))
}

// Bytes reports staged bytes.
func (w *OutputWriter) Bytes() int64 { return w.bytes }

// Commit flushes, fsyncs and atomically renames the staged file into place.
func (w *OutputWriter) Commit() error {
	if err := w.tmp.Sync(); err != nil {
		return diskError(err.Error())
	}
	if err := w.tmp.Close(); err != nil {
		return diskError(err.Error())
	}
	// Refuse to clobber an existing, validated output.
	if _, err := os.Stat(w.final); err == nil {
		return diskError("refusing to overwrite existing committed output: " + w.final)
	}
	if err := os.Rename(w.tmpPath, w.final); err != nil {
		return diskError(err.Error())
	}
	if dir, err := os.Open(w.dir); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// Abort discards the staged file without touching the final output.
func (w *OutputWriter) Abort() {
	_ = w.tmp.Close()
	_ = os.Remove(w.tmpPath)
}

// VerifyOutput recomputes a committed file's hash and size and compares
// them against the journal record.
func VerifyOutput(path, wantHash string, wantBytes int64) error {
	f, err := os.Open(path)
	if err != nil {
		return diskError(err.Error())
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return diskError(err.Error())
	}
	if n != wantBytes {
		return journalError("output size mismatch for " + path)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != wantHash {
		return journalError("output checksum mismatch for " + path)
	}
	return nil
}

// Rollback removes every uncommitted staged file and returns the work
// directory to its last atomic commit boundary. Committed outputs remain.
func Rollback(workDir string) error {
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return diskError(err.Error())
	}
	for _, e := range entries {
		name := e.Name()
		if len(name) > 1 && name[0] == '.' && filepath.Ext(name) == ".tmp" {
			if err := os.Remove(filepath.Join(workDir, name)); err != nil {
				return diskError(err.Error())
			}
		}
	}
	return nil
}
