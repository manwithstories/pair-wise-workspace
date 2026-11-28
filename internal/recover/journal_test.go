package recover

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMissingIsEmpty(t *testing.T) {
	j, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if j.InputDigest != "" || j.CommittedCount() != 0 {
		t.Fatalf("fresh journal not empty: %+v", j)
	}
}

func TestBindRejectsChangedInput(t *testing.T) {
	j := &Journal{}
	if err := j.Bind("digest-A"); err != nil {
		t.Fatal(err)
	}
	if err := j.Bind("digest-A"); err != nil {
		t.Fatalf("re-binding same digest must pass: %v", err)
	}
	err := j.Bind("digest-B")
	if !errors.Is(err, ErrInputChanged) {
		t.Fatalf("want ErrInputChanged, got %v", err)
	}
}

func TestCommitIsIdempotentAndConflictDetected(t *testing.T) {
	j := &Journal{InputDigest: "d"}
	c := SegmentCommit{Variant: "v0", Seq: 3, InputSHA: "i", OutputURI: "o", OutputSHA: "s", EndTick: 90000, Status: "ok"}
	if err := j.MarkCommitted(c); err != nil {
		t.Fatal(err)
	}
	// Repeated resume: same record is a no-op, no duplicate row.
	if err := j.MarkCommitted(c); err != nil {
		t.Fatal(err)
	}
	if j.CommittedCount() != 1 {
		t.Fatalf("duplicate commit written: %d", j.CommittedCount())
	}
	if !j.IsCommitted("v0", 3) || j.IsCommitted("v0", 4) {
		t.Fatal("commit lookup wrong")
	}
	if j.LastSeq("v0") != 3 || j.LastSeq("v1") != -1 {
		t.Fatalf("LastSeq wrong: %d", j.LastSeq("v0"))
	}
	bad := c
	bad.OutputSHA = "different"
	if err := j.MarkCommitted(bad); !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
}

func TestSaveLoadRoundTripAndAtomicWrite(t *testing.T) {
	root := t.TempDir()
	j := &Journal{InputDigest: "abc", Interrupted: true}
	if err := j.MarkCommitted(SegmentCommit{
		Variant: "v1", Seq: 0, OutputURI: "u", OutputSHA: "h", EndTick: 10, Status: "ok",
	}); err != nil {
		t.Fatal(err)
	}
	if err := Save(root, j); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(StatePath(root)); err != nil {
		t.Fatalf("journal not on disk: %v", err)
	}
	if _, err := os.Stat(StatePath(root) + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("temp file left behind")
	}
	got, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.InputDigest != "abc" || !got.Interrupted || got.CommittedCount() != 1 {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestCorruptJournalReturnsError(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(StateDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(StateDir(root), "journal.json"),
		[]byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil {
		t.Fatal("expected parse error")
	}
}
