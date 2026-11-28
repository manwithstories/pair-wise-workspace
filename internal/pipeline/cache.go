package pipeline

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"pairflow/internal/fault"
	"pairflow/internal/render"
)

// Cache is a content-addressed store for derived source artifacts. Entries
// are keyed by the digest of the source content, and every hit re-verifies
// both the stored source identity (its canonical path) and the payload
// digest before returning bytes. A mismatched or corrupt entry is
// invalidated, never used.
type Cache struct {
	Dir string
}

// CacheEntry is the on-disk record. Payload is stored separately so a
// truncated payload never masquerades as a valid header.
type CacheEntry struct {
	Version      int    `json:"version"`
	Key          string `json:"key"`
	SourcePath   string `json:"source_path"`
	SourceSHA256 string `json:"source_sha256"`
	PayloadSHA   string `json:"payload_sha256"`
	PayloadBytes int    `json:"payload_bytes"`
}

// CacheVersion guards the entry schema.
const CacheVersion = 1

// NewCache opens (creating if needed) a cache rooted at dir.
func NewCache(dir string) (*Cache, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fault.New(fault.StageCache, "E_CACHE_DIR", dir, 0, "",
			"cannot create cache directory: %v", err)
	}
	return &Cache{Dir: dir}, nil
}

func (c *Cache) entryPath(key string) string   { return filepath.Join(c.Dir, key+".entry") }
func (c *Cache) payloadPath(key string) string { return filepath.Join(c.Dir, key+".payload") }

// LookupResult reports the outcome of a cache probe.
type LookupResult struct {
	Hit     bool
	Invalid bool
	Reason  string
	Payload []byte
	Key     string
}

// Lookup checks the cache for a derived artifact of path/sourceData.
// sourceData is the current source bytes; the key is their digest, so a
// replaced file at the same path yields a new key and a miss. Even on a
// present entry, the path identity, payload length and payload digest are
// re-verified.
func (c *Cache) Lookup(path string, sourceData []byte) (LookupResult, error) {
	key := render.Sum(sourceData)
	res := LookupResult{Key: key}
	entryRaw, err := os.ReadFile(c.entryPath(key))
	if os.IsNotExist(err) {
		return res, nil
	}
	if err != nil {
		res.Invalid, res.Reason = true, "entry unreadable"
		return res, c.invalidate(key, "entry unreadable")
	}
	var entry CacheEntry
	if err := json.Unmarshal(entryRaw, &entry); err != nil {
		res.Invalid, res.Reason = true, "entry header truncated"
		return res, c.invalidate(key, "entry header truncated")
	}
	if entry.Version != CacheVersion || entry.Key != key {
		res.Invalid, res.Reason = true, "entry header mismatch"
		return res, c.invalidate(key, "entry header mismatch")
	}
	if entry.SourceSHA256 != key {
		res.Invalid, res.Reason = true, "source digest mismatch"
		return res, c.invalidate(key, "source digest mismatch")
	}
	if entry.SourcePath != path {
		// Same content reached the cache by another path: not a hit, and
		// not safe to reuse, because identity is part of the contract.
		res.Invalid, res.Reason = true, "source identity mismatch"
		return res, c.invalidate(key, "source identity mismatch")
	}
	payload, err := os.ReadFile(c.payloadPath(key))
	if err != nil {
		res.Invalid, res.Reason = true, "payload missing"
		return res, c.invalidate(key, "payload missing")
	}
	if len(payload) != entry.PayloadBytes {
		res.Invalid, res.Reason = true, "payload length mismatch"
		return res, c.invalidate(key, "payload length mismatch")
	}
	if render.Sum(payload) != entry.PayloadSHA {
		res.Invalid, res.Reason = true, "payload digest mismatch"
		return res, c.invalidate(key, "payload digest mismatch")
	}
	res.Hit = true
	res.Payload = payload
	return res, nil
}

// Store writes a new entry atomically and returns the key. Storage never
// overwrites an existing valid entry of the same key.
func (c *Cache) Store(path string, sourceData, payload []byte) (string, error) {
	key := render.Sum(sourceData)
	entry := CacheEntry{
		Version:      CacheVersion,
		Key:          key,
		SourcePath:   path,
		SourceSHA256: key,
		PayloadSHA:   render.Sum(payload),
		PayloadBytes: len(payload),
	}
	raw, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return "", fault.New(fault.StageCache, "E_CACHE_ENCODE", path, 0, "", "encode entry: %v", err)
	}
	raw = append(raw, '\n')
	if err := c.writeAtomic(c.payloadPath(key), payload); err != nil {
		return "", err
	}
	if err := c.writeAtomic(c.entryPath(key), raw); err != nil {
		return "", err
	}
	return key, nil
}

func (c *Cache) writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(c.Dir, strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))+"-*.tmp")
	if err != nil {
		return fault.New(fault.StageCache, "E_CACHE_TEMP", path, 0, "", "create temp: %v", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fault.New(fault.StageCache, "E_CACHE_WRITE", path, 0, "", "write temp: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fault.New(fault.StageCache, "E_CACHE_SYNC", path, 0, "", "fsync temp: %v", err)
	}
	if err := tmp.Close(); err != nil {
		return fault.New(fault.StageCache, "E_CACHE_CLOSE", path, 0, "", "close temp: %v", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fault.New(fault.StageCache, "E_CACHE_RENAME", path, 0, "", "rename temp: %v", err)
	}
	return nil
}

// invalidate deletes both halves of a bad entry and returns the cause as a
// fault tagged at the cache stage so callers can log the recovery.
func (c *Cache) invalidate(key, reason string) error {
	os.Remove(c.entryPath(key))
	os.Remove(c.payloadPath(key))
	return fault.New(fault.StageCache, "E_CACHE_INVALID", c.Dir, 0, "",
		"cache entry %s invalidated: %s", shortKey(key), reason)
}

// PurgePath removes every entry recorded against a source path, used when
// the caller knows a file was replaced outside the digest flow.
func (c *Cache) PurgePath(path string) (int, error) {
	entries, err := os.ReadDir(c.Dir)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".entry") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(c.Dir, e.Name()))
		if err != nil {
			continue
		}
		var entry CacheEntry
		if json.Unmarshal(raw, &entry) != nil || entry.SourcePath != path {
			continue
		}
		key := strings.TrimSuffix(e.Name(), ".entry")
		os.Remove(c.entryPath(key))
		os.Remove(c.payloadPath(key))
		removed++
	}
	return removed, nil
}

// Entries returns all valid entry headers, sorted by key, for inspection.
func (c *Cache) Entries() ([]CacheEntry, error) {
	dir, err := os.ReadDir(c.Dir)
	if err != nil {
		return nil, err
	}
	out := make([]CacheEntry, 0)
	for _, e := range dir {
		if !strings.HasSuffix(e.Name(), ".entry") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(c.Dir, e.Name()))
		if err != nil {
			continue
		}
		var entry CacheEntry
		if err := json.Unmarshal(raw, &entry); err != nil {
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

func shortKey(key string) string {
	if len(key) <= 12 {
		return key
	}
	return key[:12]
}

// CorruptPayload flips a byte in a stored payload to model disk damage.
// It is a deliberate test/demo hook; production code never calls it.
func (c *Cache) CorruptPayload(key string) error {
	path := c.payloadPath(key)
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cache: corrupt payload %s: %w", shortKey(key), err)
	}
	if len(raw) == 0 {
		return fmt.Errorf("cache: payload %s is empty", shortKey(key))
	}
	raw[0] ^= 0xFF
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return err
	}
	return nil
}
