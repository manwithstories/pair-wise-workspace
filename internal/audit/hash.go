// Package audit verifies repaired output against original source bytes by
// hashing each fragment's byte range.
package audit

import (
	"crypto/sha256"
	"io"

	"mediarc/internal/scan"
)

// FragmentHash is the audit record for one fragment.
type FragmentHash struct {
	ID       int
	Offset   int64
	Size     int64
	SHA256   [32]byte
	Complete bool
}

// HashFragments hashes every complete fragment's source byte range.
// Incomplete (truncated) fragments are listed but not hashed.
func HashFragments(r io.ReaderAt, frags []scan.Fragment) []FragmentHash {
	out := make([]FragmentHash, 0, len(frags))
	for _, f := range frags {
		fh := FragmentHash{ID: f.ID, Offset: f.Offset, Size: f.Size, Complete: f.Complete}
		if f.Complete {
			h := sha256.New()
			if _, err := io.Copy(h, io.NewSectionReader(r, f.Offset, f.Size)); err == nil {
				copy(fh.SHA256[:], h.Sum(nil))
			}
		}
		out = append(out, fh)
	}
	return out
}
