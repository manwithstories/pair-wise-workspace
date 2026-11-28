package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func execRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := run(args, &out, &errBuf)
	return code, out.String(), errBuf.String()
}

// fieldFloat extracts the numeric value after marker from the key=value line.
func fieldFloat(t *testing.T, out, marker string) float64 {
	t.Helper()
	idx := strings.Index(out, marker)
	if idx < 0 {
		t.Fatalf("marker %q not found in:\n%s", marker, out)
	}
	rest := out[idx+len(marker):]
	end := strings.IndexAny(rest, " \n")
	if end < 0 {
		end = len(rest)
	}
	v, err := strconv.ParseFloat(rest[:end], 64)
	if err != nil {
		t.Fatalf("parse %s%q: %v", marker, rest[:end], err)
	}
	return v
}

func TestHelpExitsZero(t *testing.T) {
	for _, args := range [][]string{{}, {"-h"}, {"--help"}} {
		code, out, _ := execRun(t, args...)
		if code != 0 {
			t.Errorf("args %v exit = %d, want 0", args, code)
		}
		if !strings.Contains(out, "relayforge demo") {
			t.Errorf("usage text missing command:\n%s", out)
		}
	}
}

func TestUnknownCommandIsUsageError(t *testing.T) {
	code, _, errOut := execRun(t, "bogus")
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(errOut, "unknown command") {
		t.Errorf("stderr = %q", errOut)
	}
}

func TestCleanCaseOutputFields(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := execRun(t, "demo", "--case", "clean",
		"--seed", "17", "--segments", "48", "--renditions", "3", "--queue", "4",
		"--workdir", dir)
	if code != 0 {
		t.Fatalf("exit = %d\nstdout=%s\nstderr=%s", code, out, errOut)
	}
	for _, field := range []string{
		"segments=48", "aligned_groups=48", "av_sync_max_ms=", "loss_recovery_rate=",
		"p95_ms=", "queue_peak=4", "blocked_by=-",
	} {
		if !strings.Contains(out, field) {
			t.Errorf("output missing %q:\n%s", field, out)
		}
	}
	// Acceptance thresholds: skew <= 2 ms, queue peak <= 4, p95 <= 250 ms.
	skew := fieldFloat(t, out, "av_sync_max_ms=")
	if skew > 2 {
		t.Errorf("av_sync_max_ms = %v, want <= 2", skew)
	}
	if p95 := fieldFloat(t, out, "p95_ms="); p95 > 250 {
		t.Errorf("p95_ms = %v, want <= 250", p95)
	}
}

func TestJSONOutput(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := execRun(t, "demo", "--case", "recover", "--workdir", dir, "--json")
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (one unrecoverable loss)\nstderr=%s", code, errOut)
	}
	var sum map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &sum); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if sum["case"] != "recover" {
		t.Errorf("case = %v", sum["case"])
	}
	rate, _ := sum["loss_recovery_rate"].(float64)
	if rate < 91.6 || rate > 91.7 {
		t.Errorf("loss_recovery_rate = %v, want ~91.67", rate)
	}
	if sum["exit_code"].(float64) != 2 {
		t.Errorf("exit_code = %v, want 2", sum["exit_code"])
	}
}

func TestBadFlagIsUsageError(t *testing.T) {
	code, _, _ := execRun(t, "demo", "--queue", "notanint")
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
}

func TestInvalidFormatIsUsageError(t *testing.T) {
	code, _, errOut := execRun(t, "demo", "--format", "xml", "--workdir", t.TempDir())
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(errOut, "format-invalid") {
		t.Errorf("stderr = %q", errOut)
	}
}

func TestBadCaseIsUsageError(t *testing.T) {
	code, _, _ := execRun(t, "demo", "--case", "nope", "--workdir", t.TempDir())
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
}

func TestOutDirIsCreated(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "verified")
	code, _, errOut := execRun(t, "demo", "--case", "clean", "--workdir", dir, "--outdir", outDir)
	if code != 0 {
		t.Fatalf("exit = %d: %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(outDir, "master.m3u8")); err != nil {
		t.Errorf("catalog master missing: %v", err)
	}
}
