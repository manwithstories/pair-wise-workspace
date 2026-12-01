package txn

import (
	"os"
	"path/filepath"
	"testing"
)

func TestJournalCommitAndRecovery(t *testing.T) {
	dir := t.TempDir()
	j, err := OpenJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Begin(StageProbe, "x"); err != nil {
		t.Fatal(err)
	}
	if j.IsCommitted(StageProbe) {
		t.Fatal("stage must not be committed before Commit")
	}
	if err := j.Commit(StageProbe, "o", 10, 5, "abc", "p"); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen: the committed stage must be replayed, probe skipped.
	j2, err := OpenJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer j2.Close()
	if !j2.IsCommitted(StageProbe) {
		t.Fatal("committed stage lost across reopen")
	}
	if j2.IsCommitted(StageAudio) {
		t.Fatal("audio was never committed")
	}
	if got := j2.FirstUncommitted(); got != StageEdit {
		t.Fatalf("got first uncommitted %q want %q", got, StageEdit)
	}
	if rec := j2.Committed(StageProbe); rec == nil || rec.SHA256 != "abc" || rec.Samples != 5 {
		t.Fatalf("commit record not restored: %+v", rec)
	}
}

func TestJournalDetectsTampering(t *testing.T) {
	dir := t.TempDir()
	j, err := OpenJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Begin(StageProbe, "x"); err != nil {
		t.Fatal(err)
	}
	if err := j.Commit(StageProbe, "o", 1, 1, "h", "p"); err != nil {
		t.Fatal(err)
	}
	j.Close()

	// Flip a byte inside a frame to corrupt its checksum.
	wf := filepath.Join(dir, journalName)
	b, _ := os.ReadFile(wf)
	b[len(b)-3] ^= 0xFF
	if err := os.WriteFile(wf, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenJournal(dir); err == nil {
		t.Fatal("expected journal checksum failure")
	}
}

func TestOutputWriterCommitAndRollback(t *testing.T) {
	dir := t.TempDir()
	w, err := NewOutputWriter(dir, "result.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if w.Bytes() != 5 {
		t.Fatalf("bytes=%d", w.Bytes())
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(dir, "result.bin")
	if _, err := os.Stat(final); err != nil {
		t.Fatalf("committed file missing: %v", err)
	}
	if err := VerifyOutput(final, w.Hash(), 5); err != nil {
		t.Fatalf("verify failed: %v", err)
	}
}

func TestRollbackRemovesStagedTmp(t *testing.T) {
	dir := t.TempDir()
	w, err := NewOutputWriter(dir, "x.bin")
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("data"))
	// Do not commit; rollback must remove the hidden tmp file.
	if err := Rollback(dir); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("staged tmp survived rollback: %s", e.Name())
		}
	}
	w.Abort()
}
