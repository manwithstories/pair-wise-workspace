package pipeline

import (
	"os"
	"testing"

	"pairflow/internal/fault"
	"pairflow/internal/render"
)

func TestCacheHitRequiresIdentityAndDigest(t *testing.T) {
	dir := t.TempDir()
	c, err := NewCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	src := []byte("subtitle one\n")
	key, err := c.Store("/media/a.srt", src, []byte("payload-a"))
	if err != nil {
		t.Fatal(err)
	}
	hit, err := c.Lookup("/media/a.srt", src)
	if err != nil {
		t.Fatal(err)
	}
	if !hit.Hit || string(hit.Payload) != "payload-a" {
		t.Fatalf("first lookup = %+v", hit)
	}
	// Replaced source at the same path: new digest means a miss.
	replaced := []byte("subtitle two\n")
	miss, err := c.Lookup("/media/a.srt", replaced)
	if err != nil {
		t.Fatalf("replaced lookup: %v", err)
	}
	if miss.Hit {
		t.Fatal("replaced source produced a cache hit")
	}
	if miss.Key == key {
		t.Error("key did not change with source content")
	}
}

func TestCacheCorruptPayloadInvalidates(t *testing.T) {
	dir := t.TempDir()
	c, _ := NewCache(dir)
	src := []byte("source")
	key, err := c.Store("/media/x.vtt", src, []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CorruptPayload(key); err != nil {
		t.Fatal(err)
	}
	res, err := c.Lookup("/media/x.vtt", src)
	if err != nil {
		fe, ok := fault.As(err)
		if !ok || fe.Code != "E_CACHE_INVALID" || fe.Stage != fault.StageCache {
			t.Errorf("invalidation error = %v", err)
		}
		return
	}
	if res.Hit || !res.Invalid {
		t.Fatalf("corrupt payload served as hit: %+v", res)
	}
}

func TestCacheIdentityMismatchInvalidates(t *testing.T) {
	dir := t.TempDir()
	c, _ := NewCache(dir)
	src := []byte("same bytes")
	if _, err := c.Store("/media/one.srt", src, []byte("p")); err != nil {
		t.Fatal(err)
	}
	res, err := c.Lookup("/media/two.srt", src)
	if err != nil {
		fe, _ := fault.As(err)
		if fe == nil || fe.Code != "E_CACHE_INVALID" {
			t.Errorf("identity mismatch error = %v", err)
		}
		return
	}
	if res.Hit || !res.Invalid {
		t.Fatalf("identity mismatch = %+v", res)
	}
}

func TestCacheTruncatedHeaderInvalidates(t *testing.T) {
	dir := t.TempDir()
	c, _ := NewCache(dir)
	src := []byte("src")
	key, err := c.Store("/media/t.srt", src, []byte("p"))
	if err != nil {
		t.Fatal(err)
	}
	entry := c.entryPath(key)
	raw, _ := os.ReadFile(entry)
	os.WriteFile(entry, raw[:10], 0o644)
	res, _ := c.Lookup("/media/t.srt", src)
	if res.Hit || !res.Invalid {
		t.Fatalf("truncated header = %+v", res)
	}
}

func TestCacheEntriesAreReproducible(t *testing.T) {
	dir := t.TempDir()
	c, _ := NewCache(dir)
	src := []byte("x")
	if _, err := c.Store("/media/r.srt", src, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	entries, err := c.Entries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d", len(entries))
	}
	key := render.Sum(src)
	if entries[0].Key != key || entries[0].SourcePath != "/media/r.srt" {
		t.Errorf("entry = %+v", entries[0])
	}
	again, _ := c.Lookup("/media/r.srt", src)
	if !again.Hit || string(again.Payload) != "payload" {
		t.Errorf("second lookup = %+v", again)
	}
}

func TestPurgePathRemovesOnlyMatchingSource(t *testing.T) {
	dir := t.TempDir()
	c, _ := NewCache(dir)
	if _, err := c.Store("/a/one.srt", []byte("1"), []byte("p1")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Store("/a/two.srt", []byte("2"), []byte("p2")); err != nil {
		t.Fatal(err)
	}
	n, err := c.PurgePath("/a/one.srt")
	if err != nil || n != 1 {
		t.Fatalf("purged %d, err %v", n, err)
	}
	entries, _ := c.Entries()
	if len(entries) != 1 || entries[0].SourcePath != "/a/two.srt" {
		t.Errorf("remaining entries = %+v", entries)
	}
}
