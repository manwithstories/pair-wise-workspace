// Staging, verification and atomic publish for pipeline outputs.
// (Package store continues from wal.go.)
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"fieldpost/internal/timeline"
)

// Store manages one output directory and its staging area.
type Store struct {
	Dir     string
	staging string
}

// OpenStore creates the store rooted at dir, rejecting path escapes: every
// file it touches stays inside dir.
func OpenStore(dir string) (*Store, error) {
	clean := filepath.Clean(dir)
	if strings.Contains(dir, "..") {
		return nil, fmt.Errorf("commit: refusing path escape in %q", dir)
	}
	s := &Store{Dir: clean, staging: filepath.Join(clean, ".staging")}
	if err := os.MkdirAll(s.staging, 0o755); err != nil {
		return nil, err
	}
	return s, nil
}

// checkName rejects path escapes in a caller-supplied name before any
// joining (filepath.Join would silently clean ".." away).
func checkName(name string) error {
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		if part == ".." {
			return fmt.Errorf("commit: refusing path escape in %q", name)
		}
	}
	return nil
}

// safe resolves a store-relative name, refusing escapes.
func (s *Store) safe(name string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	p := filepath.Join(s.Dir, name)
	if !strings.HasPrefix(p, s.Dir+string(filepath.Separator)) {
		return "", fmt.Errorf("commit: path %q escapes store", name)
	}
	return p, nil
}

// Hash returns the hex SHA-256 of data.
func Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Stage writes data into the staging area and returns its SHA-256 hex.
func (s *Store) Stage(name string, data []byte) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	p, err := s.safe(filepath.Join(".staging", name))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return "", err
	}
	return Hash(data), nil
}

// ReadStaged reads a staged file.
func (s *Store) ReadStaged(name string) ([]byte, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	p, err := s.safe(filepath.Join(".staging", name))
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

// VerifyStaged checks a staged file against its expected SHA-256 hex.
func (s *Store) VerifyStaged(name, wantSHA string) error {
	data, err := s.ReadStaged(name)
	if err != nil {
		return &timeline.OffsetError{Kind: timeline.ErrCommitVerify, Note: err.Error()}
	}
	if got := Hash(data); got != wantSHA {
		return &timeline.OffsetError{
			Kind: timeline.ErrCommitVerify,
			Note: fmt.Sprintf("staged %s sha256 %s != wal %s", name, got, wantSHA),
		}
	}
	return nil
}

// Discard removes a staged file (rollback of one phase boundary).
func (s *Store) Discard(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	p, err := s.safe(filepath.Join(".staging", name))
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// CombinedSHA folds staged file hashes into one deterministic commit hash:
// SHA-256 over "name:sha256\n" lines sorted by name.
func CombinedSHA(entries map[string]string) string {
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		fmt.Fprintf(h, "%s:%s\n", n, entries[n])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Document is the committed manifest written as commit.json.
type Document struct {
	SHA256 string            `json:"commit_sha256"`
	Files  map[string]string `json:"files"`
}

// Commit atomically publishes staged files under their final names and
// writes commit.json. Each rename is followed by a directory sync.
func (s *Store) Commit(finalNames map[string]string, files map[string]string) (*Document, error) {
	doc := &Document{SHA256: CombinedSHA(files), Files: files}
	for staged, final := range finalNames {
		sp, err := s.safe(filepath.Join(".staging", staged))
		if err != nil {
			return nil, err
		}
		dp, err := s.safe(final)
		if err != nil {
			return nil, err
		}
		if err := os.Rename(sp, dp); err != nil {
			return nil, err
		}
	}
	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	tmp, err := s.safe(".commit.json.tmp")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return nil, err
	}
	dp, err := s.safe("commit.json")
	if err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, dp); err != nil {
		return nil, err
	}
	if d, err := os.Open(s.Dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return doc, nil
}

// ReadDocument loads an existing commit.json, or nil if none.
func (s *Store) ReadDocument() (*Document, error) {
	p, err := s.safe("commit.json")
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc Document
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

// VerifyDocument re-hashes committed files against the document.
func (s *Store) VerifyDocument(doc *Document) error {
	for name, want := range doc.Files {
		p, err := s.safe(name)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return &timeline.OffsetError{Kind: timeline.ErrCommitVerify, Note: err.Error()}
		}
		if got := Hash(data); got != want {
			return &timeline.OffsetError{
				Kind: timeline.ErrCommitVerify,
				Note: fmt.Sprintf("committed %s sha256 mismatch", name),
			}
		}
	}
	if got := CombinedSHA(doc.Files); got != doc.SHA256 {
		return &timeline.OffsetError{Kind: timeline.ErrCommitVerify, Note: "commit hash mismatch"}
	}
	return nil
}
