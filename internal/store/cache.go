// Package store implements the content-addressed frame cache and the
// atomic checkpoint ledger. A cache entry is trusted only after its key
// inputs (source digest, canonical params, upstream provenance) AND its
// stored content hash both re-verify; any mismatch quarantines the entry
// and forces a recompute rather than silently serving stale bytes.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	"relay/internal/clock"
)

// CacheKey is the stable identity of one cacheable output. It folds the
// source digest, the canonical composition parameters and the upstream
// provenance chain so any upstream change invalidates the entry.
type CacheKey struct {
	SourceDigest string   `json:"source_digest"`
	Params       string   `json:"params"`
	Upstream     []string `json:"upstream"` // sorted upstream provenance IDs
}

// String renders a deterministic key encoding used as the on-disk name.
func (k CacheKey) String() string {
	up := append([]string(nil), k.Upstream...)
	sort.Strings(up)
	b, _ := json.Marshal(struct {
		S string   `json:"s"`
		P string   `json:"p"`
		U []string `json:"u"`
	}{k.SourceDigest, k.Params, up})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// cacheEntry is the metadata persisted beside each cached blob.
type cacheEntry struct {
	Key        CacheKey `json:"key"`
	ContentSHA string   `json:"content_sha"`
	Size       int64    `json:"size"`
}

// Cache is a directory-backed content cache. It is safe for single-process
// use; cross-process safety comes from temp-file-plus-rename at commit.
type Cache struct {
	root string
}

// NewCache opens (and lazily creates) a cache directory.
func NewCache(root string) (*Cache, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseCache, -1, clock.KindDigest,
			"cannot create cache root %s: %v", root, err)
	}
	return &Cache{root: filepath.Clean(root)}, nil
}

func (c *Cache) blobPath(key string) string  { return filepath.Join(c.root, key+".png") }
func (c *Cache) metaPath(key string) string  { return filepath.Join(c.root, key+".json") }
func (c *Cache) quarantineDir() string       { return filepath.Join(c.root, "quarantine") }

// Get returns cached bytes only if both the key provenance and the content
// digest re-verify. A mismatch quarantines the entry and reports a soft
// cache fault (nil bytes, nil error) so the caller recomputes; callers that
// need the diagnostic read the returned bad case.
func (c *Cache) Get(key CacheKey) ([]byte, *clock.BadCase) {
	id := key.String()
	metaBytes, err := os.ReadFile(c.metaPath(id))
	if err != nil {
		return nil, nil // cold entry is normal, not a fault
	}
	var meta cacheEntry
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return nil, c.quarantine(id, "metadata unreadable: %v", err)
	}
	// Re-verify the provenance identity, not just the file name.
	if meta.Key.String() != id {
		return nil, c.quarantine(id, "stored key %s does not match requested %s", meta.Key.String(), id)
	}
	data, err := os.ReadFile(c.blobPath(id))
	if err != nil {
		return nil, c.quarantine(id, "blob missing: %v", err)
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if got != meta.ContentSHA {
		return nil, c.quarantine(id, "content tampered: stored %s != actual %s", meta.ContentSHA, got)
	}
	return data, nil
}

// Put writes a freshly computed result through a temp file then renames it
// into place, and records its provenance metadata atomically alongside.
func (c *Cache) Put(key CacheKey, data []byte) error {
	id := key.String()
	sum := sha256.Sum256(data)
	entry := cacheEntry{Key: key, ContentSHA: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	metaBytes, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicWrite(c.blobPath(id), data); err != nil {
		return err
	}
	if err := atomicWrite(c.metaPath(id), metaBytes); err != nil {
		return err
	}
	return nil
}

// quarantine moves a suspect entry's files under quarantine/ and returns a
// non-hard bad case. Failures to move are reported but never fatal.
func (c *Cache) quarantine(id, format string, args ...any) *clock.BadCase {
	qdir := c.quarantineDir()
	_ = os.MkdirAll(qdir, 0o755)
	for _, p := range []string{c.blobPath(id), c.metaPath(id)} {
		if _, err := os.Stat(p); err == nil {
			_ = os.Rename(p, filepath.Join(qdir, filepath.Base(p)))
		}
	}
	ce := clock.NewError(clock.FrameRef{}, clock.PhaseCache, -1, clock.KindDigest, format, args...)
	return clock.NewBadCase(ce, id, false)
}

// QuarantineCount reports how many files currently sit in quarantine.
func (c *Cache) QuarantineCount() int {
	entries, err := os.ReadDir(c.quarantineDir())
	if err != nil {
		return 0
	}
	return len(entries)
}

// atomicWrite writes data to a sibling temp file and renames it over the
// target, so readers never observe a partially written frame.
func atomicWrite(target string, data []byte) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return clock.NewError(clock.FrameRef{}, clock.PhaseCheckpoint, -1, clock.KindDigest,
			"temp file in %s: %v", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return clock.NewError(clock.FrameRef{}, clock.PhaseCheckpoint, -1, clock.KindDigest,
			"write %s: %v", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return clock.NewError(clock.FrameRef{}, clock.PhaseCheckpoint, -1, clock.KindDigest,
			"sync %s: %v", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return clock.NewError(clock.FrameRef{}, clock.PhaseCheckpoint, -1, clock.KindDigest,
			"close %s: %v", tmpName, err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return clock.NewError(clock.FrameRef{}, clock.PhaseCheckpoint, -1, clock.KindDigest,
			"rename %s -> %s: %v", tmpName, target, err)
	}
	return nil
}
