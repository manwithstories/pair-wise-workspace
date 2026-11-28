package checkpoint

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"metaflow/internal/index"
	"metaflow/internal/model"
)

func store(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	return New(dir), dir
}

func TestSaveLoadRoundTrip(t *testing.T) {
	s, _ := store(t)
	f := &File{
		ManifestDigest: "abc",
		InputDigests:   map[string]string{"1": "d1", "2": "d2"},
		Pages:          []index.PageMeta{{Index: 0, FirstTime: 1, LastTime: 2, Count: 3, Bytes: 99}},
		EventDigest:    "deadbeef",
	}
	if err := s.Save(f); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.ManifestDigest != "abc" || got.EventDigest != "deadbeef" {
		t.Fatalf("got %+v", got)
	}
	if got.Version != 1 || len(got.Pages) != 1 || got.InputDigests["2"] != "d2" {
		t.Fatalf("got %+v", got)
	}
}

func TestLoadMissingIsNil(t *testing.T) {
	s, _ := store(t)
	f, err := s.Load()
	if err != nil || f != nil {
		t.Fatalf("f=%v err=%v", f, err)
	}
}

func TestSaveIsAtomicAndLeavesNoTemp(t *testing.T) {
	s, dir := store(t)
	if err := s.Save(&File{ManifestDigest: "x", InputDigests: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != Name {
			t.Fatalf("unexpected leftover %q", e.Name())
		}
	}
}

func TestVerifyDetectsManifestAndInputChanges(t *testing.T) {
	f := &File{ManifestDigest: "m1", InputDigests: map[string]string{"1": "a", "2": "b"}}
	ok := map[int]string{1: "a", 2: "b"}
	if err := Verify(f, "m1", ok); err != nil {
		t.Fatalf("expected match: %v", err)
	}
	for _, tc := range []struct {
		manifest string
		inputs   map[int]string
		id       int
	}{
		{"m2", ok, 0},
		{"m1", map[int]string{1: "a", 2: "changed"}, 2},
		{"m1", map[int]string{1: "a"}, 0},
		{"m1", map[int]string{1: "a", 2: "b", 3: "c"}, 0},
	} {
		err := Verify(f, tc.manifest, tc.inputs)
		var me *model.MediaError
		if !errors.As(err, &me) || me.Code != model.CodeCheckpointDigest {
			t.Fatalf("case %+v: err=%v", tc, err)
		}
		if tc.id != 0 && me.TrackID != tc.id {
			t.Fatalf("case %+v: track=%d", tc, me.TrackID)
		}
	}
}

func TestDigestHelpers(t *testing.T) {
	if DigestOf([]byte("abc")) != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal("sha256 mismatch")
	}
	h, err := ParseDigest(DigestOf([]byte("x")))
	if err != nil {
		t.Fatal(err)
	}
	if HexDigest(h) != DigestOf([]byte("x")) {
		t.Fatal("round trip mismatch")
	}
	if _, err := ParseDigest("zz"); err == nil {
		t.Fatal("expected error")
	}
}

func TestRemoveAndCorruptCheckpoint(t *testing.T) {
	s, dir := store(t)
	if err := os.WriteFile(filepath.Join(dir, Name), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(); err == nil {
		t.Fatal("expected decode error")
	}
	if err := s.Remove(); err != nil {
		t.Fatal(err)
	}
	if f, err := s.Load(); err != nil || f != nil {
		t.Fatalf("after remove: %v %v", f, err)
	}
}
