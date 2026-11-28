package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"relay/internal/clock"
)

func sampleKey() CacheKey {
	return CacheKey{SourceDigest: "abc", Params: "640x360|main;", Upstream: []string{"u1", "u2"}}
}

func TestCachePutGetRoundTrip(t *testing.T) {
	c, err := NewCache(filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}
	key := sampleKey()
	payload := []byte("frame-bytes-001")
	if err := c.Put(key, payload); err != nil {
		t.Fatal(err)
	}
	got, bc := c.Get(key)
	if bc != nil {
		t.Fatalf("clean entry must not fault: %+v", bc)
	}
	if string(got) != string(payload) {
		t.Fatalf("round trip mismatch: %q", got)
	}
}

func TestCacheColdMiss(t *testing.T) {
	c, _ := NewCache(filepath.Join(t.TempDir(), "cache"))
	if got, bc := c.Get(sampleKey()); got != nil || bc != nil {
		t.Fatalf("cold miss must be nil,nil got %v %+v", got, bc)
	}
}

func TestCacheKeyProvenanceSensitive(t *testing.T) {
	k1 := sampleKey()
	k2 := sampleKey()
	k2.Upstream = []string{"u2", "u1"} // reordered must canonicalize equal
	if k1.String() != k2.String() {
		t.Fatal("upstream order must not change key")
	}
	k3 := sampleKey()
	k3.Params = "different"
	if k1.String() == k3.String() {
		t.Fatal("different params must change key")
	}
	k4 := sampleKey()
	k4.SourceDigest = "fff"
	if k1.String() == k4.String() {
		t.Fatal("different source digest must change key")
	}
}

func TestCacheTamperedBlobQuarantined(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	c, _ := NewCache(dir)
	key := sampleKey()
	payload := []byte("original")
	if err := c.Put(key, payload); err != nil {
		t.Fatal(err)
	}
	// Tamper the blob bytes without touching metadata, simulating a
	// rewritten cache file.
	id := key.String()
	if err := os.WriteFile(c.blobPath(id), []byte("tampered!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, bc := c.Get(key)
	if got != nil || bc == nil || bc.Kind != clock.KindDigest || bc.Phase != clock.PhaseCache {
		t.Fatalf("tampered blob must yield cache digest fault, got %v %+v", got, bc)
	}
	if c.QuarantineCount() == 0 {
		t.Fatal("tampered entry must be moved to quarantine")
	}
	// Re-put then get must succeed (recompute path).
	if err := c.Put(key, payload); err != nil {
		t.Fatal(err)
	}
	if got2, bc2 := c.Get(key); bc2 != nil || string(got2) != string(payload) {
		t.Fatalf("recomputed entry must verify, got %v %+v", got2, bc2)
	}
}

func TestCacheMetadataIdentityMismatch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	c, _ := NewCache(dir)
	key := sampleKey()
	c.Put(key, []byte("x"))
	// Point metadata at a different provenance identity.
	id := key.String()
	meta := cacheEntry{Key: CacheKey{SourceDigest: "zzz"}, ContentSHA: "00"}
	b, _ := json.Marshal(meta)
	os.WriteFile(c.metaPath(id), b, 0o644)
	if _, bc := c.Get(key); bc == nil || bc.Phase != clock.PhaseCache {
		t.Fatalf("identity mismatch must be quarantined, got %+v", bc)
	}
}

func TestCheckpointCommitAndResume(t *testing.T) {
	dir := t.TempDir()
	cp, err := OpenCheckpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cp.LastComplete() != -1 {
		t.Fatal("fresh ledger must start at -1")
	}
	for i := int64(0); i < 3; i++ {
		if err := cp.Commit(FrameResult{Index: i, PTSMS: i * 40, OutputSHA: hexSHA(i)}); err != nil {
			t.Fatalf("commit %d: %v", i, err)
		}
	}
	// Simulate process restart: reopen from disk.
	cp2, err := OpenCheckpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cp2.LastComplete() != 2 || len(cp2.Results()) != 3 {
		t.Fatalf("resume state wrong: last=%d n=%d", cp2.LastComplete(), len(cp2.Results()))
	}
	// Retrying an already committed frame must be rejected as duplicate.
	err = cp2.Commit(FrameResult{Index: 1, OutputSHA: "whatever"})
	ce, ok := clock.AsError(err)
	if !ok || ce.Kind != clock.KindDuplicate {
		t.Fatalf("duplicate commit must be rejected, got %v", err)
	}
	// Non-contiguous commit is an ordering fault.
	err = cp2.Commit(FrameResult{Index: 9, OutputSHA: "x"})
	if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindOrder {
		t.Fatalf("gap commit must be ordering fault, got %v", err)
	}
}

func TestCheckpointCorruptLedger(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "checkpoint.json"), []byte("{not json"), 0o644)
	if _, err := OpenCheckpoint(dir); err == nil {
		t.Fatal("corrupt checkpoint must be a hard fault, not silently reset")
	}
}

func TestCheckpointNoDuplicateRecords(t *testing.T) {
	cp, _ := OpenCheckpoint(t.TempDir())
	for i := int64(0); i < 5; i++ {
		if err := cp.Commit(FrameResult{Index: i, OutputSHA: hexSHA(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(cp.Results()); got != 5 {
		t.Fatalf("want 5 unique results, got %d", got)
	}
	if cp.DuplicateCount() != 0 {
		t.Fatal("ledger must report zero duplicates")
	}
}

func hexSHA(v int64) string {
	b := []byte{byte(v)}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
