// Package audit computes content digests and verifies published output.
//
// The input digest binds a checkpoint to its exact inputs (playlists and
// segment bytes, missing pages included as explicit markers). Output
// verification recomputes per-file hashes so a full rerun can prove it
// reproduced the same bytes, and an external `shasum -a 256` agrees with the
// recorded master-playlist hash.
package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"

	"metaaudit/internal/source"
)

// FileSHA256 returns the lowercase hex sha256 of one file.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// DigestInputs hashes every input artifact in a canonical order: the master
// playlist, each media playlist, then each referenced segment. Missing
// segments contribute a fixed marker so the digest stays stable while still
// reflecting the index structure; it never silently pretends bytes exist.
func DigestInputs(idx *source.Index) (string, error) {
	type entry struct {
		path    string
		missing bool
	}
	var entries []entry
	entries = append(entries, entry{path: idx.Master})
	for _, v := range idx.Variants {
		entries = append(entries, entry{path: v.Playlist})
		for _, s := range v.Segments {
			entries = append(entries, entry{path: s.Path, missing: s.Missing})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })

	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "path=%s\n", e.path)
		if e.missing {
			fmt.Fprintln(h, "status=missing")
			continue
		}
		sum, err := FileSHA256(e.path)
		if err != nil {
			return "", fmt.Errorf("audit: digest %s: %w", e.path, err)
		}
		fmt.Fprintf(h, "sha256=%s\n", sum)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// FileReport pairs an output path with its recorded and recomputed hashes.
type FileReport struct {
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	Expected string `json:"expected_sha256,omitempty"`
	Match    bool   `json:"match"`
}

// VerifyFile recomputes one output file's hash and compares with expected.
func VerifyFile(path, expected string) (FileReport, error) {
	got, err := FileSHA256(path)
	if err != nil {
		return FileReport{Path: path, Expected: expected}, err
	}
	return FileReport{Path: path, SHA256: got, Expected: expected, Match: got == expected}, nil
}

// VerifyAll checks a set of path -> expected hash, returning per-file
// results and the count of mismatches (missing files count as mismatches).
func VerifyAll(expected map[string]string) ([]FileReport, int) {
	paths := make([]string, 0, len(expected))
	for p := range expected {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var reports []FileReport
	mismatches := 0
	for _, p := range paths {
		r, err := VerifyFile(p, expected[p])
		if err != nil {
			r.Match = false
		}
		if !r.Match {
			mismatches++
		}
		reports = append(reports, r)
	}
	return reports, mismatches
}
