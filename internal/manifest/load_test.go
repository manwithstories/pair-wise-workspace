package manifest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"metaflow/internal/model"
)

func writeValid(t *testing.T, dir string, mutate func(*Manifest)) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "a.vtt"), []byte("WEBVTT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := Manifest{
		Version:          1,
		ProgramTimescale: 1000,
		Tracks: []Track{
			{TrackID: 1, Type: TypeWebVTT, Path: "a.vtt", Timescale: 1000,
				Anchors: []Anchor{{0, 0}, {1000, 900}}},
			{TrackID: 2, Type: TypeChapters, Path: "b.jsonl", Timescale: 1000,
				Anchors: []Anchor{{0, 0}, {2000, 2100}}},
		},
	}
	if mutate != nil {
		mutate(&m)
	}
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, mustJSON(t, m), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustJSON(t *testing.T, m Manifest) []byte {
	t.Helper()
	raw, err := jsonMarshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestLoadValidAndDigests(t *testing.T) {
	dir := t.TempDir()
	path := writeValid(t, dir, nil)
	f1, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(f1.Digest) != 64 {
		t.Fatalf("manifest digest %q", f1.Digest)
	}
	if len(f1.Inputs) != 2 || len(f1.Inputs[1]) != 64 || len(f1.Inputs[2]) != 64 {
		t.Fatalf("inputs=%v", f1.Inputs)
	}
	if !filepath.IsAbs(f1.Manifest.Resolved[0]) || !strings.HasSuffix(f1.Manifest.Resolved[0], "a.vtt") {
		t.Fatalf("resolved=%v", f1.Manifest.Resolved)
	}
	f2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f1.Digest != f2.Digest {
		t.Fatalf("digest not deterministic: %s != %s", f1.Digest, f2.Digest)
	}
}

func TestLoadRejectsRegressingAnchors(t *testing.T) {
	dir := t.TempDir()
	path := writeValid(t, dir, func(m *Manifest) {
		m.Tracks[0].Anchors = []Anchor{{100, 0}, {50, 10}}
	})
	_, err := Load(path)
	me, ok := model.AsMediaError(err)
	if !ok || me.Code != model.CodeAnchorOrder || me.TrackID != 1 {
		t.Fatalf("err=%v", err)
	}
}

func TestLoadRejectsTooFewAnchors(t *testing.T) {
	dir := t.TempDir()
	path := writeValid(t, dir, func(m *Manifest) { m.Tracks[1].Anchors = m.Tracks[1].Anchors[:1] })
	_, err := Load(path)
	me, ok := model.AsMediaError(err)
	if !ok || me.Code != model.CodeInvalidManifest {
		t.Fatalf("err=%v", err)
	}
}

func TestLoadRejectsUnknownTypeAndPathEscape(t *testing.T) {
	cases := []func(*Manifest){
		func(m *Manifest) { m.Tracks[0].Type = "flac" },
		func(m *Manifest) { m.Tracks[0].Path = "../escape.vtt" },
		func(m *Manifest) { m.Tracks[1].TrackID = 1 },
		func(m *Manifest) { m.ProgramTimescale = 0 },
		func(m *Manifest) { m.Version = 2 },
	}
	for i, mutate := range cases {
		dir := t.TempDir()
		path := writeValid(t, dir, mutate)
		if _, err := Load(path); err == nil {
			t.Fatalf("case %d: expected error", i)
		}
	}
}

func TestLoadRejectsMissingInput(t *testing.T) {
	dir := t.TempDir()
	path := writeValid(t, dir, func(m *Manifest) { m.Tracks[1].Path = "missing.jsonl" })
	_, err := Load(path)
	me, ok := model.AsMediaError(err)
	if !ok || me.Code != model.CodeInputIO || me.TrackID != 2 {
		t.Fatalf("err=%v", err)
	}
}

func TestLoadRejectsUnknownManifestField(t *testing.T) {
	dir := t.TempDir()
	path := writeValid(t, dir, nil)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), `"version"`, `"surprise":true,"version"`, 1))
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Load(path)
	var me *model.MediaError
	if !errors.As(err, &me) || me.Code != model.CodeInvalidManifest {
		t.Fatalf("err=%v", err)
	}
}
