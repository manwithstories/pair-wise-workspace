package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExitCodes(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "segments.tsv")

	// Small but non-trivial run so it stays fast; the bar is the same.
	if code := run([]string{"verify", "--seed", "731", "--chunks", "32",
		"--fault-profile", "all", "--manifest", manifest}); code != 0 {
		t.Fatalf("verify exit=%d want 0", code)
	}
	if _, err := os.Stat(manifest); err != nil {
		t.Fatalf("manifest not written: %v", err)
	}
}

func TestUsageErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"bogus"},
		{"verify", "--chunks", "0"},
		{"verify", "--chunks", "notanumber"},
		{"verify", "--fault-profile", "nonsense"},
		{"generate"},
		{"damage"},
		{"generate", "--out", filepath.Join(t.TempDir(), "missing", "x.wav")},
	}
	for _, args := range cases {
		if code := run(args); code != 2 {
			t.Fatalf("args %v exit=%d want 2", args, code)
		}
	}
}

func TestManifestDirectoryIsRejected(t *testing.T) {
	dir := t.TempDir()
	if code := run([]string{"verify", "--chunks", "8", "--manifest", dir}); code != 2 {
		t.Fatalf("manifest=dir exit=%d want 2", code)
	}
}

func TestGenerateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "gen.wav")
	if code := run([]string{"generate", "--seed", "3", "--chunks", "4", "--rate", "48000",
		"--bits", "24", "--channels", "2", "--out", out}); code != 0 {
		t.Fatalf("generate exit=%d", code)
	}
	if code := run([]string{"verify", "--seed", "3", "--chunks", "4", "--source", out,
		"--fault-profile", "none"}); code != 0 {
		t.Fatalf("verify on generated file exit=%d", code)
	}
}

func TestDamageCommand(t *testing.T) {
	dir := t.TempDir()
	if code := run([]string{"damage", "--seed", "731", "--out-dir", dir}); code != 0 {
		t.Fatalf("damage exit=%d", code)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 3 {
		t.Fatalf("damage wrote %d files, want 3", len(entries))
	}
}

func TestHelpExitsZero(t *testing.T) {
	if code := run([]string{"--help"}); code != 0 {
		t.Fatalf("help exit=%d", code)
	}
}
