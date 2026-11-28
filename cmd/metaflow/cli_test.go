package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runCLI invokes dispatch with captured stdout/stderr through a pipe.
func runCLI(t *testing.T, args ...string) (int, string) {
	t.Helper()
	dir := t.TempDir()
	out, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = out, out
	code := dispatch(args)
	os.Stdout, os.Stderr = oldOut, oldErr
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	return code, string(data)
}

func TestCLIEndToEndAcceptance(t *testing.T) {
	root := t.TempDir()
	clean := filepath.Join(root, "clean")
	if code, out := runCLI(t, "fixture", "--seed", "73", "--out", clean); code != 0 {
		t.Fatalf("fixture code=%d out=%s", code, out)
	}
	manifestPath := filepath.Join(clean, "manifest.json")

	full := filepath.Join(root, "full")
	code, out := runCLI(t, "run", "--manifest", manifestPath, "--work", full,
		"--queue", "8", "--max-memory-mib", "64")
	if code != 0 {
		t.Fatalf("full run code=%d out=%s", code, out)
	}
	for _, want := range []string{"events=12000", "indexed=12000", "memory_peak_mib=", "output_sha256="} {
		if !strings.Contains(out, want) {
			t.Fatalf("full output %q missing %q", out, want)
		}
	}
	if !has64Hex(out) {
		t.Fatalf("no 64-hex digest in %q", out)
	}

	resume := filepath.Join(root, "resume")
	code, out = runCLI(t, "run", "--manifest", manifestPath, "--work", resume,
		"--queue", "8", "--interrupt-after-page", "2")
	if code != exitInterrupted {
		t.Fatalf("interrupt code=%d out=%s", code, out)
	}
	code, out = runCLI(t, "run", "--manifest", manifestPath, "--work", resume,
		"--queue", "8", "--resume")
	if code != 0 {
		t.Fatalf("resume code=%d out=%s", code, out)
	}
	if !strings.Contains(out, "sha256_match=true") {
		t.Fatalf("resume output %q", out)
	}

	code, out = runCLI(t, "verify", "--left", full, "--right", resume)
	if code != 0 || !strings.Contains(out, "sha256_match=true") {
		t.Fatalf("verify code=%d out=%s", code, out)
	}
}

func TestCLIFaultExitsTwoWithExactOffset(t *testing.T) {
	root := t.TempDir()
	bad := filepath.Join(root, "bad")
	if code, out := runCLI(t, "fixture", "--seed", "73", "--out", bad,
		"--damage", "sei-length", "--at", "4096"); code != 0 {
		t.Fatalf("fixture code=%d out=%s", code, out)
	}
	code, out := runCLI(t, "run", "--manifest", filepath.Join(bad, "manifest.json"),
		"--work", filepath.Join(root, "out"))
	if code != exitInvalid {
		t.Fatalf("fault code=%d out=%s", code, out)
	}
	if !strings.Contains(out, "fault_offset_error_bytes=0") ||
		!strings.Contains(out, "source_offset=4096") ||
		!strings.Contains(out, "track_id=5") {
		t.Fatalf("fault output %q", out)
	}
}

func TestCLIResumeDigestMismatchExitsThree(t *testing.T) {
	root := t.TempDir()
	clean := filepath.Join(root, "clean")
	runCLI(t, "fixture", "--seed", "73", "--out", clean)
	work := filepath.Join(root, "work")
	runCLI(t, "run", "--manifest", filepath.Join(clean, "manifest.json"), "--work", work,
		"--interrupt-after-page", "1")

	// Tamper with one input while keeping the manifest path the same.
	cues := filepath.Join(clean, "cues.vtt")
	data, err := os.ReadFile(cues)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cues, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := runCLI(t, "run", "--manifest", filepath.Join(clean, "manifest.json"),
		"--work", work, "--resume")
	if code != exitResumeDeny {
		t.Fatalf("code=%d out=%s", code, out)
	}
	if !strings.Contains(out, "checkpoint_digest_mismatch") {
		t.Fatalf("out=%q", out)
	}
}

func TestCLIQueryReturnsSourceOffset(t *testing.T) {
	root := t.TempDir()
	clean := filepath.Join(root, "clean")
	runCLI(t, "fixture", "--seed", "73", "--out", clean)
	work := filepath.Join(root, "work")
	code, out := runCLI(t, "run", "--manifest", filepath.Join(clean, "manifest.json"),
		"--work", work, "--queue", "8", "--max-memory-mib", "64")
	if code != 0 {
		t.Fatalf("run out=%s", out)
	}
	code, out = runCLI(t, "query", "--work", work, "--at", "1009967095")
	if code != 0 {
		t.Fatalf("query code=%d out=%s", code, out)
	}
	if !strings.Contains(out, "matches=1") {
		t.Fatalf("exact-time query out=%q", out)
	}
	code, out = runCLI(t, "query", "--work", work, "--from", "1000000000", "--to", "1010000000")
	if code != 0 {
		t.Fatalf("range query code=%d out=%s", code, out)
	}
	if !strings.Contains(out, "matches=1") {
		t.Fatalf("range query out=%q", out)
	}
	if !strings.Contains(out, "source_offset=") {
		t.Fatalf("event line lacks source offset: %q", out)
	}
}

func TestCLIUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"nope"},
		{"fixture"},
		{"run", "--manifest", "x"},
		{"verify", "--left", "x"},
	} {
		if code, _ := runCLI(t, args...); code != exitUsage {
			t.Fatalf("args=%v code=%d", args, code)
		}
	}
}

func has64Hex(s string) bool {
	for _, field := range strings.Fields(s) {
		i := strings.IndexByte(field, '=')
		if i < 0 || len(field)-i-1 != 64 {
			continue
		}
		ok := true
		for _, c := range field[i+1:] {
			if !strings.ContainsRune("0123456789abcdef", c) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}
