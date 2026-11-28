package ingest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"archivist/internal/model"
)

func writeManifest(t *testing.T, m Manifest) string {
	t.Helper()
	dir := t.TempDir()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func goodManifest() Manifest {
	return Manifest{
		Representations: []Representation{{ID: "r0", Name: "a", Bandwidth: 1, Width: 2, Height: 2, Codecs: "avc1"}},
		Segments:        4,
		SegmentTicks:    90000,
		Files:           []ManifestFile{{Rel: "subs/test.vtt", Track: TrackSubtitles, Type: model.TypeSubtitle}},
	}
}

func TestLoadManifestValid(t *testing.T) {
	m, err := LoadManifest(writeManifest(t, goodManifest()))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Representations) != 1 || m.Segments != 4 {
		t.Fatalf("%+v", m)
	}
	if m.Timescale != 90000 {
		t.Fatalf("default timescale %d", m.Timescale)
	}
}

func TestLoadManifestRejects(t *testing.T) {
	cases := map[string]func(*Manifest){
		"no representations": func(m *Manifest) { m.Representations = nil },
		"duplicate id":       func(m *Manifest) { m.Representations = append(m.Representations, m.Representations[0]) },
		"escaping id":        func(m *Manifest) { m.Representations[0].ID = "../x" },
		"slash id":           func(m *Manifest) { m.Representations[0].ID = "a/b" },
		"negative segments":  func(m *Manifest) { m.Segments = -1 },
	}
	for name, mutate := range cases {
		m := goodManifest()
		mutate(&m)
		if _, err := LoadManifest(writeManifest(t, m)); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestScanRejectsPathEscape(t *testing.T) {
	m := goodManifest()
	m.Files[0].Rel = "../escape.vtt"
	dir := writeManifest(t, m)
	if _, err := Scan(dir, ScanOptions{}); err == nil {
		t.Fatal("path escape accepted")
	}
}

func TestScanRejectsOversizedFile(t *testing.T) {
	m := goodManifest()
	dir := writeManifest(t, m)
	if err := os.MkdirAll(filepath.Join(dir, "subs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "subs", "test.vtt"), []byte("WEBVTT\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Scan(dir, ScanOptions{MaxFileBytes: 4}); err == nil {
		t.Fatal("oversized file accepted")
	}
}

func TestScanRecoverableFindingIsReportedNotFatal(t *testing.T) {
	m := goodManifest()
	m.Files = append(m.Files, ManifestFile{Rel: "meta/emsg.bin", Track: TrackEmsg, Type: model.TypeEmsg})
	dir := writeManifest(t, m)
	for _, sub := range []string{"subs", "meta"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "subs", "test.vtt"), []byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A truncated emsg box is recoverable: the scan reports it and still
	// returns the healthy subtitle event.
	if err := os.WriteFile(filepath.Join(dir, "meta", "emsg.bin"), []byte{0, 0, 0, 40, 'e', 'm', 's', 'g', 0, 0, 0, 0}, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Scan(dir, ScanOptions{})
	if err != nil {
		t.Fatalf("recoverable finding stopped scan: %v", err)
	}
	if res.BadInputs != 1 || len(res.Events) != 1 {
		t.Fatalf("bad=%d events=%d", res.BadInputs, len(res.Events))
	}
	if res.Findings[0].Kind != "truncated" {
		t.Fatalf("finding %v", res.Findings[0])
	}
}

func TestScanStopsOnUnrecoverableFinding(t *testing.T) {
	m := goodManifest()
	m.Files[0].Type = model.EventType("bogus")
	dir := writeManifest(t, m)
	if err := os.MkdirAll(filepath.Join(dir, "subs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "subs", "test.vtt"), []byte("WEBVTT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Scan(dir, ScanOptions{}); err == nil {
		t.Fatal("unrecoverable type accepted")
	}
}
