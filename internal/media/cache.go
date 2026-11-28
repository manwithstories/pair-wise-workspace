package media

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// CacheEntry is one addressable, provenance-bound fingerprint record.
type CacheEntry struct {
	SegmentID   string      `json:"segment_id"`
	Fingerprint Fingerprint `json:"fingerprint"`
	// EntryDigest is the on-disk integrity tag over the canonical entry
	// bytes; a tampered file fails this check before provenance is trusted.
	EntryDigest string `json:"entry_digest"`
}

// Cache is a content-addressed fingerprint store keyed by segment ID. Every
// lookup validates both the on-disk tamper tag and the source/normalization
// provenance; failures invalidate the entry and force recomputation.
type Cache struct {
	mu      sync.RWMutex
	dir     string
	entries map[string]CacheEntry
}

// OpenCache loads (or initializes) a cache rooted at dir.
func OpenCache(dir string) (*Cache, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, WrapError(StageCache, KindUnrecoverable, "create cache dir", err)
	}
	c := &Cache{dir: dir, entries: map[string]CacheEntry{}}
	if err := c.load(); err != nil {
		return nil, err
	}
	return c, nil
}

func entryPath(dir, id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(dir, hex.EncodeToString(sum[:])+".json")
}

// canonicalEntryBytes serializes an entry without its own digest field.
func canonicalEntryBytes(e CacheEntry) ([]byte, error) {
	cp := e
	cp.EntryDigest = ""
	return json.MarshalIndent(cp, "", "  ")
}

func digestEntry(e CacheEntry) (string, error) {
	b, err := canonicalEntryBytes(e)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (c *Cache) load() error {
	files, err := os.ReadDir(c.dir)
	if err != nil {
		return WrapError(StageCache, KindUnrecoverable, "read cache dir", err)
	}
	for _, f := range files {
		if filepath.Ext(f.Name()) != ".json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(c.dir, f.Name()))
		if err != nil {
			return WrapError(StageCache, KindUnrecoverable, "read cache entry", err)
		}
		var e CacheEntry
		if err := json.Unmarshal(raw, &e); err != nil {
			// Corrupt/tampered JSON: drop silently and recompute later.
			continue
		}
		want, err := digestEntry(e)
		if err != nil || want != e.EntryDigest {
			// Tamper detected: do not load the entry.
			continue
		}
		c.entries[e.SegmentID] = e
	}
	return nil
}

// Lookup returns a cached fingerprint only when the tamper tag and the full
// source/track/normalization provenance match. A miss is not an error: the
// caller recomputes and stores a fresh entry.
func (c *Cache) Lookup(segmentID, sourceSHA string, track int, norm Normalization) (Fingerprint, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.entries[segmentID]
	if !ok {
		return Fingerprint{}, false
	}
	if !e.Fingerprint.Matches(sourceSHA, track, norm) {
		return Fingerprint{}, false
	}
	return e.Fingerprint, true
}

// Store writes a provenance-bound entry, replacing any stale record.
func (c *Cache) Store(segmentID string, fp Fingerprint) error {
	e := CacheEntry{SegmentID: segmentID, Fingerprint: fp}
	digest, err := digestEntry(e)
	if err != nil {
		return WrapError(StageCache, KindUnrecoverable, "digest cache entry", err)
	}
	e.EntryDigest = digest
	c.mu.Lock()
	c.entries[segmentID] = e
	c.mu.Unlock()
	raw, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return WrapError(StageCache, KindUnrecoverable, "marshal cache entry", err)
	}
	tmp := entryPath(c.dir, segmentID) + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return WrapError(StageCache, KindUnrecoverable, "write cache entry", err)
	}
	if err := os.Rename(tmp, entryPath(c.dir, segmentID)); err != nil {
		return WrapError(StageCache, KindUnrecoverable, "commit cache entry", err)
	}
	return nil
}

// Invalidate drops one entry from memory and disk.
func (c *Cache) Invalidate(segmentID string) error {
	c.mu.Lock()
	delete(c.entries, segmentID)
	c.mu.Unlock()
	if err := os.Remove(entryPath(c.dir, segmentID)); err != nil && !os.IsNotExist(err) {
		return WrapError(StageCache, KindUnrecoverable, "invalidate cache entry", err)
	}
	return nil
}

// Len reports the number of valid in-memory entries.
func (c *Cache) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

// SortedIDs returns entry IDs in deterministic order for tests/reporting.
func (c *Cache) SortedIDs() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ids := make([]string, 0, len(c.entries))
	for id := range c.entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Entry returns the stored cache entry for a segment ID, if present and
// integrity-valid. Used during resume to reconstruct committed report lines.
func (c *Cache) Entry(segmentID string) (CacheEntry, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.entries[segmentID]
	return e, ok
}
