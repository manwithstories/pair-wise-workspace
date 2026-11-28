// Package commit publishes a fully staged deliverable atomically.
//
// A run never writes into its final output directory.  It stages every file
// in a sibling directory, records the staged hashes, and only then renames
// the staging directory into place.  A rename within one filesystem is atomic,
// so a reader either sees the previous complete deliverable or the new one.
// If the process dies before the rename, the staging directory is left behind
// for resume to replay or discard.
package commit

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

	"github.com/clearliu/archivectl/internal/fault"
)

// ManifestFile is the name of the staging receipt written inside a stage dir.
const ManifestFile = ".stage.json"

// StagedFile is one file written into a staging directory.
type StagedFile struct {
	Name  string `json:"name"`
	SHA   string `json:"sha256"`
	Bytes int64  `json:"bytes"`
}

// Receipt is the staging receipt that lets resume prove what was staged.
type Receipt struct {
	Version int          `json:"version"`
	Out     string       `json:"out"`
	Files   []StagedFile `json:"files"`
}

// Stage is an open staging directory for one deliverable.
type Stage struct {
	dir   string
	out   string
	files []StagedFile
}

// StageDir returns the sibling staging path for an output directory.
func StageDir(out string) string {
	clean := filepath.Clean(out)
	base := filepath.Base(clean)
	parent := filepath.Dir(clean)
	return filepath.Join(parent, "."+base+".stage")
}

// NewStage creates (or reopens) the staging directory for out.  An existing
// stage from an interrupted run is removed first so staging always starts
// clean; any recoverable state lives in the journal, not here.
func NewStage(out string) (*Stage, error) {
	dir := StageDir(out)
	if err := os.RemoveAll(dir); err != nil {
		return nil, fault.New(fault.KindUnknown, "commit", fmt.Sprintf("clear staging dir %s: %v", dir, err))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fault.New(fault.KindUnknown, "commit", fmt.Sprintf("create staging dir %s: %v", dir, err))
	}
	return &Stage{dir: dir, out: out}, nil
}

// Dir returns the staging directory path.
func (s *Stage) Dir() string { return s.dir }

// Out returns the final output directory path.
func (s *Stage) Out() string { return s.out }

// Create opens a file inside the staging directory for writing.  Names are
// restricted to a single path element so a caller cannot escape the stage.
func (s *Stage) Create(name string) (*os.File, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	p := filepath.Join(s.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, fault.New(fault.KindUnknown, "commit", fmt.Sprintf("create parent for %s: %v", name, err))
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fault.New(fault.KindUnknown, "commit", fmt.Sprintf("create %s: %v", name, err))
	}
	return f, nil
}

// WriteBytes stages an in-memory artifact and records its hash.
func (s *Stage) WriteBytes(name string, data []byte) error {
	if err := checkName(name); err != nil {
		return err
	}
	p := filepath.Join(s.dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return fault.New(fault.KindUnknown, "commit", fmt.Sprintf("write %s: %v", name, err))
	}
	sum := sha256.Sum256(data)
	s.record(name, hex.EncodeToString(sum[:]), int64(len(data)))
	return nil
}

// Adopt records a file that a stage already wrote directly into the staging
// directory (for example by a streaming encoder) and hashes it now.
func (s *Stage) Adopt(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	p := filepath.Join(s.dir, name)
	sum, n, err := hashFile(p)
	if err != nil {
		return err
	}
	s.record(name, sum, n)
	return nil
}

func (s *Stage) record(name, sha string, n int64) {
	for i := range s.files {
		if s.files[i].Name == name {
			s.files[i] = StagedFile{Name: name, SHA: sha, Bytes: n}
			return
		}
	}
	s.files = append(s.files, StagedFile{Name: name, SHA: sha, Bytes: n})
}

// Files returns the staged files in sorted order.
func (s *Stage) Files() []StagedFile {
	out := append([]StagedFile(nil), s.files...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// WriteReceipt writes the staging receipt so an interrupted run can prove
// exactly which artifacts were prepared before the rename.
func (s *Stage) WriteReceipt() error {
	rc := Receipt{Version: 1, Out: s.out, Files: s.Files()}
	b, err := json.MarshalIndent(rc, "", "  ")
	if err != nil {
		return fault.New(fault.KindUnknown, "commit", fmt.Sprintf("encode receipt: %v", err))
	}
	b = append(b, '\n')
	p := filepath.Join(s.dir, ManifestFile)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		return fault.New(fault.KindUnknown, "commit", fmt.Sprintf("write receipt: %v", err))
	}
	return syncDir(s.dir)
}

// Publish atomically moves the staging directory into place.  The previous
// output, if any, is moved aside first so the final rename replaces a directory
// in one step.  On success the stage is consumed.
func (s *Stage) Publish() error {
	if err := s.WriteReceipt(); err != nil {
		return err
	}
	parent := filepath.Dir(s.out)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fault.New(fault.KindUnknown, "commit", fmt.Sprintf("create output parent: %v", err))
	}
	backup := s.out + ".previous"
	if _, err := os.Stat(s.out); err == nil {
		_ = os.RemoveAll(backup)
		if err := os.Rename(s.out, backup); err != nil {
			return fault.New(fault.KindUnknown, "commit", fmt.Sprintf("move previous output aside: %v", err))
		}
	}
	if err := os.Rename(s.dir, s.out); err != nil {
		// Best effort: put the previous output back so the archive is not lost.
		if _, statErr := os.Stat(backup); statErr == nil {
			_ = os.Rename(backup, s.out)
		}
		return fault.New(fault.KindUnknown, "commit", fmt.Sprintf("publish staging dir: %v", err))
	}
	if err := syncDir(parent); err != nil {
		return err
	}
	_ = os.RemoveAll(backup)
	s.dir = s.out
	return nil
}

// Abort removes the staging directory.
func (s *Stage) Abort() {
	if s.dir != "" && s.dir != s.out {
		_ = os.RemoveAll(s.dir)
	}
}

// ReadReceipt parses the receipt left in a staging directory, if present.
func ReadReceipt(out string) (*Receipt, error) {
	p := filepath.Join(StageDir(out), ManifestFile)
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fault.New(fault.KindUnknown, "commit", fmt.Sprintf("read stage receipt %s: %v", p, err))
	}
	var rc Receipt
	if err := json.Unmarshal(b, &rc); err != nil {
		return nil, fault.Formatf("commit", "parse stage receipt %s: %v", p, err)
	}
	if rc.Version != 1 {
		return nil, fault.Formatf("commit", "stage receipt version %d unsupported", rc.Version)
	}
	return &rc, nil
}

// PublishStaged promotes an existing, already-receipted staging directory
// left behind by an interrupted run, without rewriting any artifact.
func PublishStaged(out string) error {
	dir := StageDir(out)
	if _, err := os.Stat(dir); err != nil {
		return fault.New(fault.KindConflict, "commit", fmt.Sprintf("no staging directory at %s to resume", dir))
	}
	rc, err := ReadReceipt(out)
	if err != nil {
		return err
	}
	// Verify every staged artifact still matches the receipt before promoting.
	for _, f := range rc.Files {
		sum, n, err := hashFile(filepath.Join(dir, f.Name))
		if err != nil {
			return err
		}
		if sum != f.SHA || n != f.Bytes {
			return fault.New(fault.KindVerify, "commit", fmt.Sprintf("staged artifact %s changed since receipt", f.Name))
		}
	}
	s := &Stage{dir: dir, out: out, files: rc.Files}
	return s.Publish()
}

func checkName(name string) error {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return fault.Formatf("commit", "artifact name %q must be a single path element", name)
	}
	return nil
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fault.New(fault.KindUnknown, "commit", fmt.Sprintf("open %s: %v", path, err))
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, fault.New(fault.KindUnknown, "commit", fmt.Sprintf("hash %s: %v", path, err))
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fault.New(fault.KindUnknown, "commit", fmt.Sprintf("open dir %s: %v", dir, err))
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fault.New(fault.KindUnknown, "commit", fmt.Sprintf("sync dir %s: %v", dir, err))
	}
	return nil
}
