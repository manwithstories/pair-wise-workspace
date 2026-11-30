package checkpoint

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	if st, err := s.Load(); err != nil || st != nil {
		t.Fatalf("missing checkpoint: %v %v", st, err)
	}
	st := &State{InputDigest: "in", ParamDigest: "p", InputSize: 9}
	st.AddSegment(CommittedSegment{Index: 0, Name: "seg-000.mkv", SHA256: "aa", Fingerprint: "f0"}, 100, 1)
	st.AddSegment(CommittedSegment{Index: 1, Name: "seg-001.mkv", SHA256: "bb", Fingerprint: "f0", DuplicateOf: 0}, 200, 2)
	if err := s.Save(st); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Segments) != 2 || got.LastRecvSeq != 200 || got.NextSegment != 2 {
		t.Fatalf("state = %+v", got)
	}
	if got.DuplicateCount != 1 {
		t.Fatalf("duplicate count = %d", got.DuplicateCount)
	}
	if err := got.Verify("in", "p", 9); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyMismatch(t *testing.T) {
	st := &State{InputDigest: "a", ParamDigest: "b", InputSize: 1}
	if err := st.Verify("a", "b", 1); err != nil {
		t.Fatal(err)
	}
	if err := st.Verify("x", "b", 1); !errors.Is(err, ErrMismatch) {
		t.Fatalf("want mismatch, got %v", err)
	}
	if err := st.Verify("a", "b", 2); !errors.Is(err, ErrMismatch) {
		t.Fatalf("want size mismatch, got %v", err)
	}
}

func TestSaveIsAtomicAndStable(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	st := &State{InputDigest: "in", ParamDigest: "p", InputSize: 9}
	if err := s.Save(st); err != nil {
		t.Fatal(err)
	}
	b1, _ := os.ReadFile(s.Path())
	if err := s.Save(st); err != nil {
		t.Fatal(err)
	}
	b2, _ := os.ReadFile(s.Path())
	if string(b1) != string(b2) {
		t.Fatal("checkpoint bytes drifted on rewrite")
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if filepath.Base(e.Name()) != FileName {
			t.Fatalf("stray temp file %s", e.Name())
		}
	}
}

func TestInputDigest(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "in.rtpf")
	os.WriteFile(p, []byte("data"), 0o644)
	d1, n, err := InputDigest(p)
	if err != nil || n != 4 {
		t.Fatalf("err=%v n=%d", err, n)
	}
	d2, _, _ := InputDigest(p)
	if d1 != d2 {
		t.Fatal("digest unstable")
	}
	os.WriteFile(p, []byte("datb"), 0o644)
	d3, _, _ := InputDigest(p)
	if d1 == d3 {
		t.Fatal("digest ignored content change")
	}
}
