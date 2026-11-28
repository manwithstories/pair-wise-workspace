package commit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/clearliu/archivectl/internal/fault"
)

func TestStageAndPublish(t *testing.T) {
	out := filepath.Join(t.TempDir(), "deliverable")
	s, err := NewStage(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteBytes("a.txt", []byte("alpha")); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteBytes("b.txt", []byte("beta")); err != nil {
		t.Fatal(err)
	}
	if err := s.Publish(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.txt", "b.txt", ManifestFile} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Fatalf("%s missing after publish: %v", name, err)
		}
	}
	// The staging directory must be gone after a successful publish.
	if _, err := os.Stat(StageDir(out)); !os.IsNotExist(err) {
		t.Fatalf("staging dir still present: %v", err)
	}
}

func TestPublishReplacesPreviousOutput(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "deliverable")
	os.MkdirAll(out, 0o755)
	os.WriteFile(filepath.Join(out, "old.txt"), []byte("old"), 0o644)

	s, _ := NewStage(out)
	s.WriteBytes("new.txt", []byte("new"))
	if err := s.Publish(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "old.txt")); !os.IsNotExist(err) {
		t.Fatal("previous deliverable leaked into the new one")
	}
	if _, err := os.Stat(filepath.Join(out, "new.txt")); err != nil {
		t.Fatal("new deliverable missing")
	}
	if _, err := os.Stat(out + ".previous"); !os.IsNotExist(err) {
		t.Fatal("previous backup not cleaned up")
	}
}

func TestAbortLeavesOutputUntouched(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "deliverable")
	os.MkdirAll(out, 0o755)
	os.WriteFile(filepath.Join(out, "keep.txt"), []byte("keep"), 0o644)

	s, _ := NewStage(out)
	s.WriteBytes("temp.txt", []byte("temp"))
	s.Abort()
	if _, err := os.Stat(filepath.Join(out, "keep.txt")); err != nil {
		t.Fatal("abort disturbed existing output")
	}
	if _, err := os.Stat(StageDir(out)); !os.IsNotExist(err) {
		t.Fatal("staging dir survived abort")
	}
}

func TestResumePublishFromReceipt(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "deliverable")
	s, _ := NewStage(out)
	s.WriteBytes("master.wav", []byte("RIFFfake"))
	if err := s.WriteReceipt(); err != nil {
		t.Fatal(err)
	}
	// Simulate an interruption: the stage exists and is receipted but never
	// published.  PublishStaged must promote it without rewriting bytes.
	if err := PublishStaged(out); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(out, "master.wav"))
	if err != nil || string(b) != "RIFFfake" {
		t.Fatalf("master=%q err=%v", b, err)
	}
}

func TestResumeRejectsTamperedStage(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "deliverable")
	s, _ := NewStage(out)
	s.WriteBytes("master.wav", []byte("good"))
	s.WriteReceipt()
	os.WriteFile(filepath.Join(StageDir(out), "master.wav"), []byte("evil"), 0o644)
	err := PublishStaged(out)
	if err == nil || fault.KindOf(err) != fault.KindVerify {
		t.Fatalf("want verify fault, got %v", err)
	}
}

func TestResumeWithoutStageFails(t *testing.T) {
	out := filepath.Join(t.TempDir(), "deliverable")
	err := PublishStaged(out)
	if err == nil || fault.KindOf(err) != fault.KindConflict {
		t.Fatalf("want conflict fault, got %v", err)
	}
}

func TestStageRejectsPathEscape(t *testing.T) {
	s, _ := NewStage(filepath.Join(t.TempDir(), "d"))
	defer s.Abort()
	for _, bad := range []string{"", "../x", "a/b", "."} {
		if err := s.WriteBytes(bad, []byte("x")); err == nil {
			t.Fatalf("name %q should be rejected", bad)
		}
	}
}

func TestReceiptHashesAreStable(t *testing.T) {
	out := filepath.Join(t.TempDir(), "d")
	s, _ := NewStage(out)
	s.WriteBytes("x", []byte("payload"))
	rc, err := ReadReceiptAfterWrite(s, out)
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Files) != 1 || len(rc.Files[0].SHA) != 64 || rc.Files[0].SHA == strings.Repeat("0", 64) {
		t.Fatalf("receipt files=%+v", rc.Files)
	}
}

func ReadReceiptAfterWrite(s *Stage, out string) (*Receipt, error) {
	if err := s.WriteReceipt(); err != nil {
		return nil, err
	}
	return ReadReceipt(out)
}
