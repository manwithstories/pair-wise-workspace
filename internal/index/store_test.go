package index

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"pairflow/internal/manifest"
	"pairflow/internal/model"
)

func buildManifest(t *testing.T, dir string) *manifest.Manifest {
	t.Helper()
	writeSeg := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	writeSeg("seg0.ts", "aaaa")
	writeSeg("seg1.ts", "bbbb")
	playlist := "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\nseg0.ts\n#EXTINF:4.0,\nseg1.ts\n#EXT-X-ENDLIST\n"
	playlistPath := filepath.Join(dir, "index.m3u8")
	if err := os.WriteFile(playlistPath, []byte(playlist), 0o644); err != nil {
		t.Fatal(err)
	}
	m, _, err := manifest.ParseHLS(playlistPath)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDigestStableAndInvalidates(t *testing.T) {
	dir := t.TempDir()
	m := buildManifest(t, dir)
	idx, err := FromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	d1 := idx.InputDigest

	// Rebuilding from unchanged inputs yields the same digest.
	m2 := buildManifest(t, dir)
	idx2, err := FromManifest(m2)
	if err != nil {
		t.Fatal(err)
	}
	if idx2.InputDigest != d1 {
		t.Fatal("digest changed despite identical inputs")
	}
	if err := idx2.Validate(m2); err != nil {
		t.Fatalf("validate on unchanged input: %v", err)
	}

	// Mutate one segment's content: validation must fail with ErrStale.
	if err := os.WriteFile(filepath.Join(dir, "seg1.ts"), []byte("CHANGED"), 0o644); err != nil {
		t.Fatal(err)
	}
	m3, _, err := manifest.ParseHLS(filepath.Join(dir, "index.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if err := idx2.Validate(m3); !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v, want ErrStale", err)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	m := buildManifest(t, dir)
	idx, err := FromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	idx.Segments[0].State = model.StateDone
	idx.Segments[1].State = model.StateScanned
	idx.DriftPPM = 42
	path := filepath.Join(dir, "sub", "index.json")
	if err := idx.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Completed != 1 {
		t.Fatalf("completed = %d, want 1", loaded.Completed)
	}
	if loaded.DriftPPM != 42 || loaded.SchemaVersion != SchemaVersion {
		t.Fatalf("loaded fields mismatch: %+v", loaded)
	}
	if loaded.Segments[0].URI != "seg0.ts" {
		t.Fatalf("segment URI = %q", loaded.Segments[0].URI)
	}
}

func TestSaveIsAtomic(t *testing.T) {
	dir := t.TempDir()
	m := buildManifest(t, dir)
	idx, err := FromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "index.json")
	if err := idx.Save(path); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestStaleOnSegmentCountChange(t *testing.T) {
	dir := t.TempDir()
	m := buildManifest(t, dir)
	idx, err := FromManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	m.Segments = m.Segments[:1] // simulate a shorter manifest
	if err := idx.Validate(m); !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v, want ErrStale", err)
	}
}
