package main

import "testing"

func TestParseFlags(t *testing.T) {
	f, err := parseFlags([]string{"--seed", "41", "--frames", "240"}, []string{"seed", "frames"})
	if err != nil {
		t.Fatal(err)
	}
	if f.stringOr("seed", "") != "41" {
		t.Fatal("seed not parsed")
	}
	n, err := f.intOr("frames", 0)
	if err != nil || n != 240 {
		t.Fatalf("frames=%d err=%v", n, err)
	}
	if def, err := f.intOr("missing", 7); err != nil || def != 7 {
		t.Fatalf("default not applied: %d %v", def, err)
	}
}

func TestParseFlagsErrors(t *testing.T) {
	if _, err := parseFlags([]string{"--seed"}, []string{"seed"}); err == nil {
		t.Fatal("flag without value must error")
	}
	if _, err := parseFlags([]string{"naked"}, nil); err == nil {
		t.Fatal("non-flag token must error")
	}
	if _, err := parseFlags(nil, []string{"required"}); err == nil {
		t.Fatal("missing required flag must error")
	}
}

func TestIntOrRejectsNegativeAndGarbage(t *testing.T) {
	f := &flags{values: map[string]string{"n": "-3", "g": "abc"}}
	if _, err := f.intOr("n", 0); err == nil {
		t.Fatal("negative must be rejected")
	}
	if _, err := f.intOr("g", 0); err == nil {
		t.Fatal("non-numeric must be rejected")
	}
}

func TestInjectPlanTargets(t *testing.T) {
	p := defaultInject()
	if p.trunc == p.crc || p.crc == p.digest {
		t.Fatal("fault targets must be distinct frames")
	}
	if p.trunc[1] == p.crc[1] || p.crc[1] == p.digest[1] {
		t.Fatal("fault seq numbers must differ")
	}
}

func TestDemoTrackNamesUnique(t *testing.T) {
	seen := map[string]bool{}
	for tr := int64(0); tr < 3; tr++ {
		name := demoTrackName(tr)
		if seen[name] {
			t.Fatalf("duplicate track name %q for index %d", name, tr)
		}
		seen[name] = true
	}
	if !consumedTracks["main"] || !consumedTracks["logo"] {
		t.Fatal("main and logo must be consumed tracks")
	}
	if consumedTracks["backup"] {
		t.Fatal("backup must not be fed to the two-layer demo")
	}
}
