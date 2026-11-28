package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/clearliu/archivectl/internal/fault"
)

func baseManifest() *Manifest {
	ch2 := 2
	return &Manifest{
		Version: 1,
		Project: "test",
		Layout:  LayoutClaim{Name: "quad", Channels: 4, Map: map[string]string{"0": "L", "1": "R", "2": "Ls", "3": "Rs"}},
		Target:  Target{Name: "pcm48-24-4", SampleRate: 48000, BitDepth: 24, Channels: 4, Layout: "quad"},
		Copies: []Copy{{
			ID: "a", Path: "a.wav", Role: "primary",
			Range:     FrameRange{Start: 0, End: 100},
			ChunkSize: 10,
			Channels:  &ch2,
			Chunks: []ChunkDigest{
				{Start: 0, Frames: 50, SHA256: strings.Repeat("a", 64)},
				{Start: 50, Frames: 50, SHA256: strings.Repeat("b", 64)},
			},
		}},
	}
}

func TestValidateAcceptsWellFormed(t *testing.T) {
	if err := baseManifest().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejects(t *testing.T) {
	mut := func(f func(m *Manifest)) *Manifest { m := baseManifest(); f(m); return m }
	cases := map[string]*Manifest{
		"version":   mut(func(m *Manifest) { m.Version = 2 }),
		"no_copies": mut(func(m *Manifest) { m.Copies = nil }),
		"dup_id": mut(func(m *Manifest) {
			m.Copies = append(m.Copies, Copy{ID: "a", Path: "b.wav", Role: "backup", Range: FrameRange{0, 10}, ChunkSize: 10})
		}),
		"bad_role": mut(func(m *Manifest) { m.Copies[0].Role = "mirror" }),
		"two_primary": mut(func(m *Manifest) {
			m.Copies = append(m.Copies, Copy{ID: "b", Path: "b", Role: "primary", Range: FrameRange{0, 10}, ChunkSize: 10})
		}),
		"empty_range":     mut(func(m *Manifest) { m.Copies[0].Range = FrameRange{5, 5} }),
		"frames_mismatch": mut(func(m *Manifest) { m.Copies[0].Frames = 99 }),
		"chunk_gap": mut(func(m *Manifest) {
			m.Copies[0].Chunks[1].Start = 51
		}),
		"chunk_short": mut(func(m *Manifest) {
			m.Copies[0].Chunks[1].Frames = 49
		}),
		"chunk_hex":   mut(func(m *Manifest) { m.Copies[0].Chunks[0].SHA256 = strings.Repeat("Z", 64) }),
		"chunk_upper": mut(func(m *Manifest) { m.Copies[0].Chunks[0].SHA256 = strings.Repeat("A", 64) }),
		"bad_target":  mut(func(m *Manifest) { m.Target.BitDepth = 12 }),
		"color_unknown_copy": mut(func(m *Manifest) {
			m.ColorTags = []ColorTag{{Copy: "zz", Channel: 0, Label: "red"}}
		}),
		"color_bad_channel": mut(func(m *Manifest) {
			m.ColorTags = []ColorTag{{Copy: "a", Channel: 2, Label: "red"}}
		}),
		"color_empty": mut(func(m *Manifest) {
			m.ColorTags = []ColorTag{{Copy: "a", Channel: 0, Label: "  "}}
		}),
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			err := m.Validate()
			if err == nil {
				t.Fatal("expected validation failure")
			}
			if fault.KindOf(err) != fault.KindFormat {
				t.Fatalf("kind=%v want format: %v", fault.KindOf(err), err)
			}
		})
	}
}

func TestLoadResolvesRelativePaths(t *testing.T) {
	dir := t.TempDir()
	m := baseManifest()
	m.Copies[0].Path = "clean/take.wav"
	raw, _ := json.Marshal(m)
	p := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "clean", "take.wav")
	if got.Copies[0].Path != want {
		t.Fatalf("path=%q want %q", got.Copies[0].Path, want)
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "m.json")
	os.WriteFile(p, []byte(`{"version":1,"project":"x","target":{},"copies":[],"mystery":1}`), 0o600)
	if _, err := Load(p); err == nil || fault.KindOf(err) != fault.KindFormat {
		t.Fatalf("want format error, got %v", err)
	}
}

func TestLoadRejectsOversize(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "m.json")
	f, _ := os.Create(p)
	f.Truncate(MaxManifestBytes + 1)
	f.Close()
	if _, err := Load(p); err == nil {
		t.Fatal("expected oversize rejection")
	}
}

func TestSortCopiesDeterministic(t *testing.T) {
	ch := 2
	m := baseManifest()
	m.Copies = append(m.Copies,
		Copy{ID: "z", Path: "z", Role: "backup", Range: FrameRange{0, 10}, ChunkSize: 10, Channels: &ch},
		Copy{ID: "b", Path: "b", Role: "backup", Range: FrameRange{0, 10}, ChunkSize: 10, Channels: &ch})
	m.SortCopies()
	if got := m.CopyIDs(); got[0] != "a" || got[1] != "b" || got[2] != "z" {
		t.Fatalf("order=%v", got)
	}
}
