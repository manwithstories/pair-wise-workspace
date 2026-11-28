// Package pipeline orchestrates demux, metadata normalisation, clock
// repair, index building and chunked commits, plus crash-safe resume
// and end-to-end verification.
package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"archive/internal/model"
	"archive/internal/store"
)

// Exit codes of the command-line adapter.
const (
	ExitOK            = 0
	ExitInputRejected = 2
	ExitIndexCorrupt  = 3
	ExitStopped       = 75
)

// FormatVersion is mixed into the config digest.
const FormatVersion = 1

// Config controls one pipeline run.
type Config struct {
	WorkDir        string // all paths must stay inside
	AssetsDir      string // default: WorkDir/assets
	IndexDir       string // default: WorkDir/index
	ReportPath     string // default: WorkDir/report.json
	Seed           int64
	ChunkSize      int // index entries per chunk
	SegmentWindow  int // packets per repair/hash window
	StopAfterChunk int // commit this many chunks then exit 75; 0 = run to completion
}

// Segment is one hashed repair window of a track.
type Segment struct {
	AssetID     string `json:"asset_id"`
	StreamIndex int    `json:"stream_index"`
	Index       int    `json:"index"`
	Quarantined bool   `json:"quarantined"`
	Packets     int    `json:"packets"`
	SHA256      string `json:"sha256"`
}

// Report is the deterministic, reviewable output of a completed run.
type Report struct {
	InputSHA256  string              `json:"input_sha256"`
	ConfigSHA256 string              `json:"config_sha256"`
	Assets       []string            `json:"assets"`
	Tracks       []model.TrackRecord `json:"tracks"`
	Errors       []model.ErrorRecord `json:"errors"`
	Segments     []Segment           `json:"segments"`
	Quarantined  int                 `json:"quarantined"`
	ChunkDigests []string            `json:"chunk_digests"`
}

func (c *Config) withDefaults() Config {
	out := *c
	if out.AssetsDir == "" {
		out.AssetsDir = filepath.Join(out.WorkDir, "assets")
	}
	if out.IndexDir == "" {
		out.IndexDir = filepath.Join(out.WorkDir, "index")
	}
	if out.ReportPath == "" {
		out.ReportPath = filepath.Join(out.WorkDir, "report.json")
	}
	if out.ChunkSize <= 0 {
		out.ChunkSize = 64
	}
	if out.SegmentWindow <= 0 {
		out.SegmentWindow = 96
	}
	return out
}

// contained verifies every writable path stays inside WorkDir. The
// assets directory is read-only and may be shared with another run.
func (c *Config) contained() error {
	root, err := filepath.Abs(c.WorkDir)
	if err != nil {
		return err
	}
	for _, p := range []string{c.IndexDir, c.ReportPath} {
		ap, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		if ap != root && !strings.HasPrefix(ap, root+string(filepath.Separator)) {
			return fmt.Errorf("path %s escapes work directory %s", p, root)
		}
	}
	return nil
}

// ListAssets returns the sorted asset file names inside the assets dir.
func ListAssets(assetsDir string) ([]string, error) {
	ents, err := os.ReadDir(assetsDir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		n := strings.ToLower(e.Name())
		if strings.HasSuffix(n, ".mp4") || strings.HasSuffix(n, ".mxf") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// InputDigest hashes the sorted asset names and file contents.
func InputDigest(assetsDir string, assets []string) (string, error) {
	h := sha256.New()
	for _, a := range assets {
		h.Write([]byte(a))
		f, err := os.Open(filepath.Join(assetsDir, a))
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(h, f); err != nil {
			f.Close()
			return "", err
		}
		f.Close()
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ConfigDigest hashes the run-defining parameters.
func ConfigDigest(c Config) string {
	raw, _ := json.Marshal(struct {
		Chunk, Window, Version int
		Seed                   int64
	}{c.ChunkSize, c.SegmentWindow, FormatVersion, c.Seed})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SaveReport atomically writes report.json.
func SaveReport(path string, r *Report) error {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadReport reads a previously written report.
func LoadReport(path string) (*Report, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Report
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// openStore validates an existing checkpoint against the current input
// and configuration, rolls back incomplete chunks and returns the store
// plus checkpoint. The exit code is non-zero when resume must be
// refused (input rejected / committed index corrupt).
func openStore(cfg Config, inputSHA, configSHA string) (*store.ChunkStore, *store.Checkpoint, int, error) {
	cs, err := store.NewChunkStore(cfg.IndexDir)
	if err != nil {
		return nil, nil, ExitOK, err
	}
	ckpt, err := store.LoadCheckpoint(cfg.IndexDir)
	if err != nil {
		return nil, nil, ExitIndexCorrupt, err
	}
	if ckpt == nil {
		ckpt = &store.Checkpoint{InputSHA256: inputSHA, ConfigSHA256: configSHA}
		if err := ckpt.Save(cfg.IndexDir); err != nil {
			return nil, nil, ExitOK, err
		}
		return cs, ckpt, ExitOK, nil
	}
	if ckpt.InputSHA256 != inputSHA {
		return nil, nil, ExitInputRejected, fmt.Errorf("%s: checkpoint %s != current %s",
			model.ErrInputChanged, ckpt.InputSHA256, inputSHA)
	}
	if ckpt.ConfigSHA256 != configSHA {
		return nil, nil, ExitInputRejected, fmt.Errorf("%s: checkpoint %s != current %s",
			model.ErrConfigChanged, ckpt.ConfigSHA256, configSHA)
	}
	bad, err := ckpt.VerifyCommitted(cs)
	if err != nil {
		return nil, nil, ExitIndexCorrupt, fmt.Errorf("%s: chunk %d: %v", model.ErrChunkCorrupt, bad, err)
	}
	if err := cs.RemoveChunksFrom(ckpt.Committed()); err != nil {
		return nil, nil, ExitOK, err
	}
	return cs, ckpt, ExitOK, nil
}
