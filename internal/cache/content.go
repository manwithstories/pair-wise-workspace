// Package cache implements a content-addressed, strictly revalidated local
// cache of parse results. A hit is never trusted on the key alone: the
// source is re-read and its digest, origin id, parser version and timebase
// configuration must all match, or the entry is invalidated and recomputed.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"mediasync/internal/model"
)

// SchemaVersion changes whenever the on-disk entry format changes.
const SchemaVersion = 1

// Fingerprint captures every input dimension that can change a parse
// result. All four must match for a cache entry to remain valid.
type Fingerprint struct {
	SourceHash    string `json:"source_hash"`
	OriginID      string `json:"origin_id"`
	ParserVersion string `json:"parser_version"`
	TimebaseCfg   string `json:"timebase_cfg"`
}

// Entry is one cached parse result.
type Entry struct {
	Schema      int           `json:"schema"`
	Fingerprint Fingerprint    `json:"fingerprint"`
	Events      []model.Event `json:"events"`
	ResultHash  string        `json:"result_hash"`
}

// Store is a directory-backed cache. The zero value is not usable; create
// one with Open.
type Store struct {
	dir string
}

// Open creates or opens a cache directory. Path traversal in the directory
// itself is the caller's responsibility; entry names are always hex digests.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// HashBytes returns the hex sha256 of source bytes.
func HashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Key is the content address derived solely from the fingerprint. It is a
// 64-character hex file name, so no user-controlled path component can
// escape the cache directory.
func Key(fp Fingerprint) string {
	h := sha256.New()
	h.Write([]byte(fp.SourceHash))
	h.Write([]byte{0})
	h.Write([]byte(fp.OriginID))
	h.Write([]byte{0})
	h.Write([]byte(fp.ParserVersion))
	h.Write([]byte{0})
	h.Write([]byte(fp.TimebaseCfg))
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) path(key string) (string, error) {
	// Defense in depth: reject anything that is not a bare hex file name.
	if len(key) != 64 {
		return "", model.NewError(model.ErrCodePathEscape, s.dir, "", "cache key length invalid")
	}
	for _, c := range []byte(key) {
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
		if !isHex {
			return "", model.NewError(model.ErrCodePathEscape, s.dir, "", "cache key not hex")
		}
	}
	return filepath.Join(s.dir, key+".json"), nil
}

// Lookup loads an entry. A missing entry returns (nil, nil). Any structural
// problem invalidates the entry: the file is quarantined and a structured
// error is returned so the caller can recompute.
func (s *Store) Lookup(fp Fingerprint) (*Entry, error) {
	p, err := s.path(Key(fp))
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		s.quarantine(p, raw)
		return nil, model.NewError(model.ErrCodeCache, s.dir, "", "cache entry unreadable: "+err.Error())
	}
	if e.Schema != SchemaVersion || e.Fingerprint != fp {
		s.quarantine(p, raw)
		return nil, model.NewError(model.ErrCodeCache, s.dir, "", "cache fingerprint mismatch; invalidated")
	}
	if e.ResultHash == "" || HashEvents(e.Events) != e.ResultHash {
		s.quarantine(p, raw)
		return nil, model.NewError(model.ErrCodeCache, s.dir, "", "cache payload tampered; invalidated")
	}
	return &e, nil
}

// Put writes an entry atomically (temp file + rename) with the result hash
// computed from the events it stores.
func (s *Store) Put(fp Fingerprint, events []model.Event) (*Entry, error) {
	e := &Entry{
		Schema:      SchemaVersion,
		Fingerprint: fp,
		Events:      events,
		ResultHash:  HashEvents(events),
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	p, err := s.path(Key(fp))
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(s.dir, ".tmp-*")
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpName, p); err != nil {
		return nil, err
	}
	return e, nil
}

// quarantine moves a bad entry aside rather than deleting it, preserving
// the evidence for later inspection.
func (s *Store) quarantine(path string, raw []byte) {
	bad := path + ".bad"
	_ = os.WriteFile(bad, raw, 0o600)
	_ = os.Remove(path)
}

// HashEvents is the canonical digest of a parse result. JSON encoding with
// sorted map keys makes it independent of map iteration order.
func HashEvents(events []model.Event) string {
	raw, err := json.Marshal(events)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
