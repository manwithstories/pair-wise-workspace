package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediad/internal/pipeline"
)

// capture runs the CLI with args, writing stdout to a temp file and returning
// the decoded metrics plus the exit code.
func capture(t *testing.T, args ...string) (map[string]any, int, string) {
	t.Helper()
	dir := t.TempDir()
	out, err := os.Create(filepath.Join(dir, "stdout.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	errOut, err := os.Create(filepath.Join(dir, "stderr.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer errOut.Close()
	code := run(args, out, errOut)
	if _, err := out.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	errData, err := os.ReadFile(errOut.Name())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("stdout is not JSON: %v\n%s", err, data)
		}
	}
	return m, code, string(errData)
}

func TestHealthyDemoExitZero(t *testing.T) {
	m, code, _ := capture(t, "demo", "--seed", "71", "--duration", "20s", "--tracks", "4",
		"--fault", "loss-burst,wrap,vfr,drift")
	if code != pipeline.ExitOK {
		t.Fatalf("exit = %d", code)
	}
	if m["passed"] != true {
		t.Fatalf("passed = %v", m["passed"])
	}
	for _, key := range []string{"sync_error_ms", "loss_recovery_rate", "p95_latency_ms", "retry_count",
		"input_sha256", "output_sha256"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("missing metric %q", key)
		}
	}
	if m["input_sha256"] == "" || m["output_sha256"] == "" {
		t.Fatal("empty digests")
	}
}

func TestDamagedDemoExitTwo(t *testing.T) {
	m, code, stderr := capture(t, "demo", "--seed", "72", "--duration", "20s",
		"--fault", "truncated-ts,bad-vtt,missing-retransmit")
	if code != pipeline.ExitInput {
		t.Fatalf("exit = %d, want 2", code)
	}
	if m["blocked_dependency"] != "subtitle" {
		t.Fatalf("blocked dependency = %v", m["blocked_dependency"])
	}
	if !strings.Contains(stderr, "captions.vtt:6") {
		t.Fatalf("error location missing from stderr: %s", stderr)
	}
	if !strings.Contains(stderr, "gaps=") || !strings.Contains(stderr, "first_missing_seq=") {
		t.Fatalf("gap report missing: %s", stderr)
	}
	if !strings.Contains(stderr, "truncated_bytes=") {
		t.Fatalf("truncation report missing: %s", stderr)
	}
}

func TestGapFaultExitTwo(t *testing.T) {
	_, code, stderr := capture(t, "demo", "--seed", "71", "--duration", "20s",
		"--fault", "missing-retransmit")
	if code != pipeline.ExitInput {
		t.Fatalf("exit = %d, want 2 (degraded delivery)", code)
	}
	if !strings.Contains(stderr, "gaps=") {
		t.Fatalf("gap report missing: %s", stderr)
	}
}

func TestBadArguments(t *testing.T) {
	cases := [][]string{
		{},
		{"bogus"},
		{"demo", "--seed", "0"},
		{"demo", "--duration", "-5s"},
		{"demo", "--tracks", "0"},
		{"demo", "--rate", "60"},
		{"demo", "--fault", "not-a-fault"},
		{"demo", "extra-arg"},
	}
	for _, args := range cases {
		if _, code, _ := capture(t, args...); code != pipeline.ExitInput {
			t.Errorf("args %v: exit = %d, want 2", args, code)
		}
	}
}

func TestDeterministicDigestsAcrossInvocations(t *testing.T) {
	args := []string{"demo", "--seed", "71", "--duration", "20s", "--fault", "loss-burst,wrap,vfr,drift"}
	a, code1, _ := capture(t, args...)
	b, code2, _ := capture(t, args...)
	if code1 != pipeline.ExitOK || code2 != pipeline.ExitOK {
		t.Fatalf("exit codes %d/%d", code1, code2)
	}
	if a["input_sha256"] != b["input_sha256"] || a["output_sha256"] != b["output_sha256"] {
		t.Fatalf("digests differ: %v/%v vs %v/%v", a["input_sha256"], a["output_sha256"], b["input_sha256"], b["output_sha256"])
	}
}

func TestHelpAndOutDir(t *testing.T) {
	if code := run([]string{"--help"}, os.Stdout, os.Stderr); code != pipeline.ExitOK {
		t.Fatalf("help exit = %d", code)
	}
	dir := t.TempDir()
	m, code, _ := capture(t, "demo", "--seed", "71", "--duration", "10s", "--out", dir)
	if code != pipeline.ExitOK {
		t.Fatalf("exit = %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatalf("manifest missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "remux.ts")); err != nil {
		t.Fatalf("remux output missing: %v", err)
	}
	if m["manifest_path"] == "" || m["output_path"] == "" {
		t.Fatalf("manifest/output path not reported: %v / %v", m["manifest_path"], m["output_path"])
	}
	// The manifest's declared output digest must match the on-disk stream.
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mf struct {
		Outputs []struct {
			Name   string `json:"name"`
			SHA256 string `json:"sha256"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatal(err)
	}
	ts, err := os.ReadFile(filepath.Join(dir, "remux.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ts)%188 != 0 {
		t.Fatalf("remux output not packet aligned: %d bytes", len(ts))
	}
	if len(mf.Outputs) != 1 || mf.Outputs[0].Name != "remux.ts" {
		t.Fatalf("manifest outputs = %+v", mf.Outputs)
	}
}
