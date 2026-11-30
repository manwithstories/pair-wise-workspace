package checkpoint

import (
	"os"
	"path/filepath"
	"testing"
)

const fp = "deadbeef"

func commit3(t *testing.T, dir string) string {
	t.Helper()
	w, err := Open(dir, fp, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		data := []byte{byte(i), byte(i + 1), byte(i + 2)}
		if _, err := w.CommitChunk(data, uint64(i*10), uint64(i*10+9)); err != nil {
			t.Fatal(err)
		}
	}
	return w.Digest()
}

func TestResumeConsistent(t *testing.T) {
	dir := t.TempDir()
	d1 := commit3(t, dir)
	// simulate the process restarting: reopen and verify
	w, err := Open(dir, fp, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := w.VerifyResume(fp)
	if err != nil || !ok {
		t.Fatalf("resume: ok=%v err=%v", ok, err)
	}
	if w.NextChunk() != 3 {
		t.Fatalf("next chunk=%d, want 3", w.NextChunk())
	}
	// a fresh run over the same input must yield the identical digest
	dir2 := t.TempDir()
	if d2 := commit3(t, dir2); d2 != d1 {
		t.Fatalf("digests differ across runs: %s vs %s", d1, d2)
	}
}

func TestInterruptedCommitIgnored(t *testing.T) {
	dir := t.TempDir()
	commit3(t, dir)
	// crash mid-commit: stray tmp files must not corrupt the index
	os.WriteFile(filepath.Join(dir, "chunk-000003.bin.tmp"), []byte{9, 9}, 0o644)
	os.WriteFile(filepath.Join(dir, "index.json.tmp"), []byte("{"), 0o644)
	w, err := Open(dir, fp, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if w.NextChunk() != 3 {
		t.Fatalf("interrupted commit leaked: next=%d", w.NextChunk())
	}
	if ok, err := w.VerifyResume(fp); !ok || err != nil {
		t.Fatalf("resume after crash: ok=%v err=%v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "chunk-000003.bin.tmp")); !os.IsNotExist(err) {
		t.Fatal("stale tmp file not cleaned")
	}
}

func TestFingerprintMismatch(t *testing.T) {
	dir := t.TempDir()
	commit3(t, dir)
	w, _ := Open(dir, "other-input", 1<<20)
	if ok, err := w.VerifyResume("other-input"); ok || err == nil {
		t.Fatalf("fingerprint mismatch not detected: ok=%v err=%v", ok, err)
	}
}

func TestCorruptedChunkDetected(t *testing.T) {
	dir := t.TempDir()
	commit3(t, dir)
	// bit-rot in a committed chunk
	p := filepath.Join(dir, "chunk-000001.bin")
	data, _ := os.ReadFile(p)
	data[0] ^= 0xFF
	os.WriteFile(p, data, 0o644)
	w, _ := Open(dir, fp, 1<<20)
	if ok, err := w.VerifyResume(fp); ok || err == nil {
		t.Fatalf("corruption not detected: ok=%v err=%v", ok, err)
	}
}

func TestChunkSizeLimit(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, fp, 8)
	if _, err := w.CommitChunk(make([]byte, 16), 0, 15); err == nil {
		t.Fatal("oversized chunk accepted")
	}
	if w.NextChunk() != 0 {
		t.Fatal("rejected chunk was committed")
	}
}

func TestDigestLength(t *testing.T) {
	dir := t.TempDir()
	d := commit3(t, dir)
	if len(d) != 64 {
		t.Fatalf("digest len=%d, want 64 hex chars", len(d))
	}
}
