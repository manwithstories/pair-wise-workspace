package media

import (
	"os"
	"path/filepath"
	"testing"
)

func sampleInput(id, src string, track int, norm Normalization, n int) FingerprintInput {
	in := FingerprintInput{SegmentID: id, Source: src, TrackIndex: track, Normalization: norm}
	for i := 0; i < n; i++ {
		in.VideoSamples = append(in.VideoSamples, SampleHash([]byte{byte(i), byte(track)}))
	}
	return in
}

func TestFingerprintDeterministicAndDistinct(t *testing.T) {
	norm := Normalization{TrackIndex: 0, Rotation: 90, Width: 40, Height: 50,
		Crop: Crop{Width: 50, Height: 40}}
	a, err := ComputeFingerprint(sampleInput("s1", "a.mp4", 0, norm, 4), "sha-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ComputeFingerprint(sampleInput("s1", "a.mp4", 0, norm, 4), "sha-a")
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash != b.Hash || len(a.Hash) != 64 {
		t.Fatal("fingerprint not deterministic or not sha256 hex")
	}
	// Different normalization parameters must change the hash.
	norm2 := norm
	norm2.Rotation = 180
	c, _ := ComputeFingerprint(sampleInput("s1", "a.mp4", 0, norm2, 4), "sha-a")
	if c.Hash == a.Hash {
		t.Fatal("normalization change did not alter fingerprint")
	}
	// Different source digest must NOT change the content hash (that is what
	// makes cross-origin dedup work); it only changes the provenance field.
	d, _ := ComputeFingerprint(sampleInput("s1", "b.mp4", 0, norm, 4), "sha-b")
	if d.Hash != a.Hash || d.SourceSHA != "sha-b" {
		t.Fatal("content hash must stay source-independent while provenance differs")
	}
	// But distinct samples still produce a distinct content hash.
	e, _ := ComputeFingerprint(sampleInput("s1", "a.mp4", 0, norm, 5), "sha-a")
	if e.Hash == a.Hash {
		t.Fatal("different samples must produce a different content hash")
	}
}

func TestFingerprintMatchesProvenance(t *testing.T) {
	norm := Normalization{TrackIndex: 1, Rotation: 0}
	fp, err := ComputeFingerprint(sampleInput("s", "a.mp4", 1, norm, 2), "deadbeef")
	if err != nil {
		t.Fatal(err)
	}
	if !fp.Matches("deadbeef", 1, norm) {
		t.Fatal("identical provenance should match")
	}
	if fp.Matches("cafebabe", 1, norm) {
		t.Fatal("different source digest must not match")
	}
	if fp.Matches("deadbeef", 2, norm) {
		t.Fatal("different track must not match")
	}
	changed := norm
	changed.Rotation = 270
	if fp.Matches("deadbeef", 1, changed) {
		t.Fatal("different normalization must not match")
	}
}

func TestCacheHitAndProvenanceMiss(t *testing.T) {
	dir := t.TempDir()
	cache, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	norm := Normalization{TrackIndex: 0, Rotation: 90}
	fp, _ := ComputeFingerprint(sampleInput("seg-1", "a.mp4", 0, norm, 3), "src-1")
	if err := cache.Store("seg-1", fp); err != nil {
		t.Fatal(err)
	}
	// Reopen from disk to prove persistence and the integrity tag validate.
	reopened, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reopened.Lookup("seg-1", "src-1", 0, norm); !ok || got.Hash != fp.Hash {
		t.Fatal("cache hit failed after reopen")
	}
	if _, ok := reopened.Lookup("seg-1", "src-2", 0, norm); ok {
		t.Fatal("stale source digest must miss and force recompute")
	}
	if _, ok := reopened.Lookup("seg-1", "src-1", 0, Normalization{TrackIndex: 0, Rotation: 180}); ok {
		t.Fatal("normalization mismatch must miss")
	}
}

func TestCacheTamperedEntryRejected(t *testing.T) {
	dir := t.TempDir()
	cache, _ := OpenCache(dir)
	norm := Normalization{TrackIndex: 0}
	fp, _ := ComputeFingerprint(sampleInput("seg-x", "a.mp4", 0, norm, 2), "src")
	if err := cache.Store("seg-x", fp); err != nil {
		t.Fatal(err)
	}
	// Tamper the on-disk entry's hash without updating the integrity tag.
	p := entryPath(dir, "seg-x")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), raw...)
	tampered[len(tampered)-3] = '0' ^ '1' // flip a hex char near the end
	if err := os.WriteFile(p, tampered, 0o644); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.Lookup("seg-x", "src", 0, norm); ok {
		t.Fatal("tampered cache entry must be rejected")
	}
	if reopened.Len() != 0 {
		t.Fatalf("tampered entry must not load, len=%d", reopened.Len())
	}
}

func TestCacheRecomputeAfterInvalidate(t *testing.T) {
	dir := t.TempDir()
	cache, _ := OpenCache(dir)
	norm := Normalization{TrackIndex: 0}
	fp, _ := ComputeFingerprint(sampleInput("seg", "a.mp4", 0, norm, 1), "src")
	_ = cache.Store("seg", fp)
	if err := cache.Invalidate("seg"); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.Lookup("seg", "src", 0, norm); ok {
		t.Fatal("invalidated entry must miss")
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.Base(entryPath(dir, "seg")))); !os.IsNotExist(err) {
		t.Fatal("cache file not removed")
	}
	// Recompute and store a fresh entry.
	fp2, _ := ComputeFingerprint(sampleInput("seg", "a.mp4", 0, norm, 1), "src")
	_ = cache.Store("seg", fp2)
	if got, ok := cache.Lookup("seg", "src", 0, norm); !ok || got.Hash != fp2.Hash {
		t.Fatal("recompute+store failed")
	}
}
