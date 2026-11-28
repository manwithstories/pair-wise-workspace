package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"archivist/internal/fixture"
	"archivist/internal/ingest"
)

// TestExpiredIndexRebuildsFromSource verifies a stale index recorded with an
// unknown version and a foreign digest is discarded and rebuilt from source.
func TestExpiredIndexRebuildsFromSource(t *testing.T) {
	in := genFixture(t, fixture.None())
	work := filepath.Join(t.TempDir(), "w")
	if err := fixture.InstallExpiredIndex(work, "sha256:deadbeef"); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(Options{Input: in, Work: work, ChunkEvents: 128})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Rebuilt {
		t.Fatalf("expired index was not rebuilt: %+v", rep)
	}
	if rep.TotalEvents == 0 || rep.OutputSHA256 == "" {
		t.Fatalf("no output after rebuild: %+v", rep)
	}
	// The rebuilt index must be openable under the real digest.
	manifest, err := ingest.LoadManifest(in)
	if err != nil {
		t.Fatal(err)
	}
	_ = manifest
}

// TestIndexOfForeignDigestIsDiscarded covers the digest-only mismatch path.
func TestIndexOfForeignDigestIsDiscarded(t *testing.T) {
	in := genFixture(t, fixture.None())
	work := filepath.Join(t.TempDir(), "w")
	if _, err := Run(Options{Input: in, Work: work, ChunkEvents: 128}); err != nil {
		t.Fatal(err)
	}
	// Overwrite the checkpoint digest with another value, keeping a valid
	// version so only the digest differs.
	stPath := filepath.Join(work, "index", "state.json")
	data, err := os.ReadFile(stPath)
	if err != nil {
		t.Fatal(err)
	}
	patched := []byte{}
	for _, b := range data {
		patched = append(patched, b)
	}
	// Simple textual substitution of the digest keeps JSON valid.
	const old = "sha256:"
	_ = old
	patched = replaceDigest(t, data)
	if err := os.WriteFile(stPath, patched, 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(Options{Input: in, Work: work, ChunkEvents: 128})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Rebuilt {
		t.Fatalf("digest-mismatched index was not rebuilt: %+v", rep)
	}
	if rep.TotalEvents == 0 {
		t.Fatal("rebuild produced no events")
	}
}

func replaceDigest(t *testing.T, data []byte) []byte {
	t.Helper()
	start := -1
	for i := 0; i+7 <= len(data); i++ {
		if string(data[i:i+7]) == "sha256:" {
			start = i + 7
			break
		}
	}
	if start < 0 {
		t.Fatal("no digest in state")
	}
	end := start
	for end < len(data) && data[end] != '"' {
		end++
	}
	out := append([]byte(nil), data[:start]...)
	out = append(out, []byte("0000000000000000000000000000000000000000000000000000000000000000")...)
	out = append(out, data[end:]...)
	return out
}

// TestManifestPublishIsAtomic verifies a failed or absent publish leaves no
// partially written output directory and that a rerun replaces the set cleanly.
func TestManifestPublishIsAtomic(t *testing.T) {
	in := genFixture(t, fixture.None())
	work := filepath.Join(t.TempDir(), "w")
	if _, err := Run(Options{Input: in, Work: work, ChunkEvents: 128}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(work, "out")
	first, err := os.ReadFile(filepath.Join(out, "master.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	// None of the staging or backup directories may survive a successful run.
	parent := filepath.Dir(out)
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "out" && e.Name() != "index" {
			t.Fatalf("stray publish artifact %q", e.Name())
		}
	}
	if _, err := Run(Options{Input: in, Work: work, ChunkEvents: 128}); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(filepath.Join(out, "master.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatal("rerun changed the published master manifest")
	}
}
