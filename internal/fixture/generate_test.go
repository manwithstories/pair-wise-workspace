package fixture

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"archivist/internal/ingest"
)

func TestGenerateAndScanClean(t *testing.T) {
	dir := t.TempDir()
	g, err := Generate(Config{Out: dir, Seed: 37, Damage: None()})
	if err != nil {
		t.Fatal(err)
	}
	if g.SegmentCount != 36 {
		t.Fatalf("segment count %d", g.SegmentCount)
	}
	for _, name := range []string{"manifest.json", "subs/main.vtt", "subs/main.srt", "meta/id3.bin", "meta/emsg.bin", "meta/sei.bin"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			t.Fatalf("missing %s", name)
		}
	}
	sr, err := ingest.Scan(dir, ingest.ScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sr.BadInputs != 0 {
		t.Fatalf("clean fixture has %d findings: %v", sr.BadInputs, sr.Findings)
	}
	if sr.SourceDigest != g.SourceDigest {
		t.Fatalf("digest mismatch: fixture %s scan %s", g.SourceDigest, sr.SourceDigest)
	}
	if len(sr.Events) < 500 {
		t.Fatalf("events %d", len(sr.Events))
	}
	if len(sr.Representations) != 3 {
		t.Fatalf("representations %d", len(sr.Representations))
	}
}

func TestGenerateAllDamage(t *testing.T) {
	dir := t.TempDir()
	g, err := Generate(Config{Out: dir, Seed: 37, Damage: AllDamage()})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"truncated-subtitle", "emsg-out-of-range", "sei-overrun", "time-overflow", "expired-index", "source-digest"}
	if strings.Join(g.Injected, ",") != strings.Join(want, ",") {
		t.Fatalf("injected %v", g.Injected)
	}
	sr, err := ingest.Scan(dir, ingest.ScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sr.BadInputs != 4 {
		for _, f := range sr.Findings {
			t.Logf("finding: %v", f)
		}
		t.Fatalf("bad inputs %d want 4", sr.BadInputs)
	}
	if !sr.HasFirstOffset || sr.FirstBadOffset < 0 {
		t.Fatalf("no first offset")
	}
	// The overflow finding must be attributed to a named source file.
	foundOverflow := false
	for _, f := range sr.Findings {
		if string(f.Kind) == "overflow" && f.File != "" {
			foundOverflow = true
		}
	}
	if !foundOverflow {
		t.Fatalf("overflow finding lacks file provenance: %v", sr.Findings)
	}
}

func TestGenerateDeterministic(t *testing.T) {
	gen := func() (Generated, map[string]string) {
		dir := t.TempDir()
		g, err := Generate(Config{Out: dir, Seed: 37, Damage: AllDamage()})
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, name := range g.Files {
			data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
			if err != nil {
				t.Fatal(err)
			}
			files[name] = string(data)
		}
		return g, files
	}
	g1, f1 := gen()
	g2, f2 := gen()
	if g1.SourceDigest != g2.SourceDigest {
		t.Fatalf("digest unstable: %s vs %s", g1.SourceDigest, g2.SourceDigest)
	}
	for name, data := range f1 {
		if f2[name] != data {
			t.Fatalf("%s not deterministic", name)
		}
	}
}

func TestParseDamage(t *testing.T) {
	d, err := ParseDamage("all")
	if err != nil || !d.TruncatedSubtitle || !d.SourceDigestRift {
		t.Fatalf("all: %+v err=%v", d, err)
	}
	if d, err := ParseDamage(""); err != nil || d != (Damage{}) {
		t.Fatalf("none: %+v err=%v", d, err)
	}
	if _, err := ParseDamage("bogus"); err == nil {
		t.Fatal("unknown damage accepted")
	}
}

func TestGenerateRequiresOut(t *testing.T) {
	if _, err := Generate(Config{}); err == nil {
		t.Fatal("missing out accepted")
	}
}
