package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"fieldpost/internal/timeline"
)

func TestWALRoundTrip(t *testing.T) {
	dir := t.TempDir()
	w := OpenWAL(filepath.Join(dir, "wal.log"))
	if err := w.Append(Record{Phase: "ingest", Offset: 100, Payload: []byte("a:hash1")}); err != nil {
		t.Fatal(err)
	}
	if err := w.Append(Record{Phase: "ledger", Offset: 200, Payload: []byte("b:hash2")}); err != nil {
		t.Fatal(err)
	}
	recs, err := w.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Phase != "ingest" || recs[1].Offset != 200 {
		t.Fatalf("recs=%+v", recs)
	}
	if err := w.Reset(); err != nil {
		t.Fatal(err)
	}
	recs, err = w.ReadAll()
	if err != nil || len(recs) != 0 {
		t.Fatalf("after reset recs=%v err=%v", recs, err)
	}
}

func TestWALChecksumFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wal.log")
	w := OpenWAL(path)
	_ = w.Append(Record{Phase: "ingest", Offset: 1, Payload: []byte("ok")})
	_ = w.Append(Record{Phase: "sync", Offset: 2, Payload: []byte("bad")})
	data, _ := os.ReadFile(path)
	data[len(data)-3] ^= 0xFF // corrupt second record payload
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := w.ReadAll()
	if err == nil || !errors.Is(err, timeline.ErrCommitVerify) {
		t.Fatalf("want ErrCommitVerify, got %v", err)
	}
	if len(recs) != 1 || recs[0].Phase != "ingest" {
		t.Fatalf("valid prefix not preserved: %+v", recs)
	}
}

func TestWALTruncatedTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wal.log")
	w := OpenWAL(path)
	_ = w.Append(Record{Phase: "ingest", Offset: 1, Payload: []byte("ok")})
	_ = w.Append(Record{Phase: "sync", Offset: 2, Payload: []byte("tail")})
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, data[:len(data)-5], 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := w.ReadAll()
	if !errors.Is(err, timeline.ErrCommitVerify) {
		t.Fatalf("want ErrCommitVerify, got %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("valid prefix lost: %+v", recs)
	}
}

func TestStageVerifyRollbackCommit(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	sha1, err := s.Stage("01-a.bin", []byte("phase-one"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stage("02-b.bin", []byte("phase-two")); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyStaged("01-a.bin", sha1); err != nil {
		t.Fatal(err)
	}
	// Roll back phase 2, rerun it deterministically: same hash.
	if err := s.Discard("02-b.bin"); err != nil {
		t.Fatal(err)
	}
	sha2a, _ := s.Stage("02-b.bin", []byte("phase-two"))
	sha2b, _ := s.Stage("02-c.bin", []byte("phase-two"))
	if sha2a != sha2b {
		t.Fatalf("rerun hash mismatch: %s vs %s", sha2a, sha2b)
	}
	files := map[string]string{"a.bin": sha1, "b.bin": sha2a}
	doc, err := s.Commit(map[string]string{"01-a.bin": "a.bin", "02-b.bin": "b.bin"}, files)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyDocument(doc); err != nil {
		t.Fatal(err)
	}
	// A second identical commit must produce the identical hash.
	if got := CombinedSHA(files); got != doc.SHA256 {
		t.Fatalf("commit hash not deterministic")
	}
	loaded, err := s.ReadDocument()
	if err != nil || loaded == nil || loaded.SHA256 != doc.SHA256 {
		t.Fatalf("reload failed: %v %+v", err, loaded)
	}
}

func TestVerifyStagedDetectsTamper(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenStore(dir)
	sha, _ := s.Stage("x.bin", []byte("original"))
	if err := s.VerifyStaged("x.bin", sha); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, ".staging", "x.bin")
	if err := os.WriteFile(p, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyStaged("x.bin", sha); !errors.Is(err, timeline.ErrCommitVerify) {
		t.Fatalf("want ErrCommitVerify, got %v", err)
	}
}

func TestPathEscapeRejected(t *testing.T) {
	if _, err := OpenStore(filepath.Join(t.TempDir(), "ok")); err != nil {
		t.Fatalf("legit dir rejected: %v", err)
	}
	if _, err := OpenStore("../escape"); err == nil {
		t.Fatal("path escape accepted")
	}
	s, _ := OpenStore(t.TempDir())
	if _, err := s.Stage("../evil", []byte("x")); err == nil {
		t.Fatal("staged path escape accepted")
	}
}
