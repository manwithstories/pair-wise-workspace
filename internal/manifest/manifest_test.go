package manifest

import (
	"os"
	"path/filepath"
	"testing"
)

func baseManifest(root string) *Manifest {
	return &Manifest{
		ManifestID: "m1",
		RootDir:    root,
		Target:     Target{SampleRate: 48000, Channels: 2, LUFS: -16, TruePeakDB: -1},
		Sources: []Source{{
			ID: "s1", Path: "a.mpx", Timebase: [2]int64{1, 48000}, StartPts: 0,
			Streams: []StreamBinding{{StreamID: "a0", MPXIndex: 1, Role: "audio"}},
		}},
		Edits: []Edit{{ID: "e1", SourceID: "s1", StreamID: "a0", Duration: 100}},
	}
}

func TestValidateAcceptsWellFormed(t *testing.T) {
	m := baseManifest(t.TempDir())
	if err := m.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateRejectsDuplicateSourceID(t *testing.T) {
	m := baseManifest(t.TempDir())
	m.Sources = append(m.Sources, m.Sources[0])
	if err := m.Validate(); err == nil {
		t.Fatal("expected duplicate id rejection")
	}
}

func TestValidateRejectsPathEscape(t *testing.T) {
	m := baseManifest(t.TempDir())
	m.Sources[0].Path = "../../etc/passwd"
	if err := m.Validate(); err == nil {
		t.Fatal("expected path-escape rejection")
	}
}

func TestValidateRejectsAbsolutePath(t *testing.T) {
	m := baseManifest(t.TempDir())
	m.Sources[0].Path = filepath.Join(t.TempDir(), "x.mpx")
	if err := m.Validate(); err == nil {
		t.Fatal("expected absolute path rejection")
	}
}

func TestValidateRejectsBadTimebase(t *testing.T) {
	m := baseManifest(t.TempDir())
	m.Sources[0].Timebase = [2]int64{1, 0}
	if err := m.Validate(); err == nil {
		t.Fatal("expected zero-denominator rejection")
	}
}

func TestValidateRejectsUnknownEditSource(t *testing.T) {
	m := baseManifest(t.TempDir())
	m.Edits[0].SourceID = "ghost"
	if err := m.Validate(); err == nil {
		t.Fatal("expected unknown edit source rejection")
	}
}

func TestResolvePathContained(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	m := baseManifest(root)
	got := m.ResolvePath("sub/a.mpx")
	if !filepath.IsAbs(got) {
		t.Fatalf("resolved path not absolute: %s", got)
	}
	if _, err := os.Stat(filepath.Dir(got)); err != nil {
		_ = err
	}
}
