// Package audit verifies segment integrity by comparing SHA-256 hashes of
// written segment files against the hashes recorded at commit time.
package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

// SHA256Bytes returns the hex SHA-256 of b.
func SHA256Bytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SHA256File returns the hex SHA-256 of the file at path.
func SHA256File(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return SHA256Bytes(data), nil
}

// SegmentHash binds a segment URI to its committed hash.
type SegmentHash struct {
	URI  string
	Hash string
}

// VerifySegments re-hashes each segment file under dir and compares it with
// the committed hash. It returns the number of matches, the total, and the
// list of mismatches (missing files count as mismatches).
func VerifySegments(dir string, expected []SegmentHash) (matched, total int, errs []error) {
	total = len(expected)
	for _, e := range expected {
		got, err := SHA256File(filepath.Join(dir, e.URI))
		if err != nil {
			errs = append(errs, fmt.Errorf("audit: %s: %v", e.URI, err))
			continue
		}
		if got != e.Hash {
			errs = append(errs, fmt.Errorf("audit: %s: hash mismatch", e.URI))
			continue
		}
		matched++
	}
	return matched, total, errs
}
