// Package pipeline orchestrates the parse -> align -> manifest stages with
// content-addressed caching, atomic checkpoints, provenance recording and
// resumable, idempotent execution.
package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"mediasync/internal/cache"
	"mediasync/internal/checkpoint"
	"mediasync/internal/manifest"
	"mediasync/internal/model"
	"mediasync/internal/provenance"
)

// Stage order is the canonical checkpoint and rollback order.
var stageOrder = []string{model.StageParse, model.StageAlign, model.StageManifest}

// Options configures one run.
type Options struct {
	InputDir      string
	OutputDir     string
	CheckpointPath string
	CacheDir      string
	Resume        bool
	InterruptAfter string // stage name; empty runs to completion
	Renditions    []manifest.RenditionConfig
	SegmentCount  int
}

// Metrics is the terminal-facing summary of a run.
type Metrics struct {
	Events           int
	AlignedMaxSkew   int64
	SourceHashVerified int
	CacheHits        int
	CacheMisses      int
	ManifestSHA256   string
	ResumeMS         int64
	Interrupted      bool
	Outputs          []string
}

// Runner holds the collaborating stores.
type Runner struct {
	opts   Options
	cache  *cache.Store
	cp     *checkpoint.Store
	record *provenance.Record
}

// New constructs a runner and opens the cache directory.
func New(opts Options) (*Runner, error) {
	if err := validatePaths(opts); err != nil {
		return nil, err
	}
	cs, err := cache.Open(opts.CacheDir)
	if err != nil {
		return nil, err
	}
	runID := deriveRunID(opts)
	return &Runner{
		opts:   opts,
		cache:  cs,
		cp:     checkpoint.New(opts.CheckpointPath),
		record: provenance.New(runID),
	}, nil
}

func validatePaths(opts Options) error {
	for _, p := range []string{opts.InputDir, opts.OutputDir, opts.CacheDir, opts.CheckpointPath} {
		if p == "" {
			return model.NewError(model.ErrCodeArgument, "", "", "a required path is empty")
		}
		if containsDotDot(p) {
			return model.NewError(model.ErrCodePathEscape, p, "", "path contains '..'")
		}
	}
	if info, err := os.Stat(opts.InputDir); err != nil || !info.IsDir() {
		return model.NewError(model.ErrCodeArgument, opts.InputDir, "",
			"input directory does not exist")
	}
	if opts.SegmentCount <= 0 {
		return model.NewError(model.ErrCodeArgument, "", "", "segment count must be positive")
	}
	if len(opts.Renditions) == 0 {
		return model.NewError(model.ErrCodeArgument, "", "", "at least one rendition required")
	}
	return nil
}

func containsDotDot(p string) bool {
	for _, part := range splitPath(p) {
		if part == ".." {
			return true
		}
	}
	return false
}

func splitPath(p string) []string {
	var parts []string
	cur := ""
	for _, c := range p {
		if c == '/' || c == filepath.Separator {
			parts = append(parts, cur)
			cur = ""
		} else {
			cur += string(c)
		}
	}
	return append(parts, cur)
}

func deriveRunID(opts Options) string {
	h := sha256.Sum256([]byte(opts.InputDir + "|" + opts.OutputDir + "|" +
		fmt.Sprint(opts.SegmentCount) + "|" + fmt.Sprint(opts.Resume)))
	return hex.EncodeToString(h[:16])
}

// discoveredFile is one source track located on disk.
type discoveredFile struct {
	kind     string
	relPath  string
	absPath  string
	data     []byte
	originID string
}
