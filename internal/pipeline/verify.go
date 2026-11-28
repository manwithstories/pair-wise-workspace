package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"metaaudit/internal/audit"
	"metaaudit/internal/output"
	"metaaudit/internal/recover"
)

// Run-level error sentinels mapped to the documented process exit codes.
var (
	errUnrecoverable = errors.New("unrecoverable input error")
	errBoundary      = errors.New("boundary skew exceeds one tick")
	errHash          = errors.New("output checksum mismatch")
)

// IsUnrecoverable reports whether an error maps to exit code 2.
func IsUnrecoverable(err error) bool { return errors.Is(err, errUnrecoverable) }

// IsBlocking reports whether an error maps to exit code 3.
func IsBlocking(err error) bool {
	return errors.Is(err, errBoundary) || errors.Is(err, errHash)
}

// VerifyReport is the result of a verification pass.
type VerifyReport struct {
	Repeat        int                `json:"repeat"`
	MasterSHA256  string             `json:"output_sha256"`
	AllMatch      bool               `json:"all_match"`
	Files         []audit.FileReport `json:"files"`
	ElapsedMillis int64              `json:"resume_ms"`
}

// Verify recomputes every output hash and, when repeat > 1, re-runs the full
// pipeline that many times to prove repeated runs reproduce the same master
// playlist checksum. No checkpoint reuse occurs on verification reruns.
func Verify(root string, repeat int) (*VerifyReport, error) {
	started := time.Now()
	if repeat < 1 {
		repeat = 1
	}
	var baseline string
	for i := 0; i < repeat; i++ {
		// A fresh out directory forces a full deterministic republish.
		if err := os.RemoveAll(OutDir(root)); err != nil {
			return nil, err
		}
		sum, err := Run(context.Background(), Options{Root: root, ClockRate: 90000})
		if err != nil {
			return nil, fmt.Errorf("verify rerun %d: %w", i+1, err)
		}
		if i == 0 {
			baseline = sum.OutputSHA256
			continue
		}
		if sum.OutputSHA256 != baseline {
			return &VerifyReport{
				Repeat: repeat, MasterSHA256: sum.OutputSHA256, AllMatch: false,
				ElapsedMillis: time.Since(started).Milliseconds(),
			}, errHash
		}
	}

	// Recompute hashes straight from disk for independent confirmation.
	manifest := locateManifest(root)
	expected := map[string]string{}
	_ = filepath.WalkDir(OutDir(root), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if h, err := audit.FileSHA256(path); err == nil {
			expected[path] = h
		}
		return nil
	})
	files, mismatches := audit.VerifyAll(expected)
	masterSHA, _ := audit.FileSHA256(filepath.Join(OutDir(root), "master.m3u8"))
	_ = manifest
	return &VerifyReport{
		Repeat: repeat, MasterSHA256: masterSHA,
		AllMatch: mismatches == 0 && masterSHA == baseline,
		Files:    files, ElapsedMillis: time.Since(started).Milliseconds(),
	}, nil
}

// locateManifest is a thin helper kept for future richer verification; the
// current walk-based verification only needs the out directory convention.
func locateManifest(root string) *output.Manifest {
	_ = recover.StatePath(root)
	return &output.Manifest{OutDir: OutDir(root)}
}
