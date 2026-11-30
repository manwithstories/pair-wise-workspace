package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediascan/internal/fixture"
	"mediascan/internal/pipeline"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestHelpExitsZero(t *testing.T) {
	code, out, _ := runCLI(t, "help")
	if code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(out, "mediascan") || !strings.Contains(out, "demo") {
		t.Fatalf("help output = %q", out)
	}
}

func TestUnknownCommandFails(t *testing.T) {
	code, _, errOut := runCLI(t, "frobnicate")
	if code != exitFailure {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(errOut, "unknown command") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestBadLossFails(t *testing.T) {
	code, _, errOut := runCLI(t, "demo", "--loss", "2")
	if code != exitFailure {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(errOut, "loss") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestDemoPrintsAcceptanceKeys(t *testing.T) {
	code, out, errOut := runCLI(t, "demo", "--seed", "42", "--loss", "0.01",
		"--slow-consumer-ms", "8", "--buffer-bytes", "65536", "--duration-seconds", "10")
	if code != exitOK {
		t.Fatalf("exit = %d stderr=%s", code, errOut)
	}
	for _, key := range []string{
		"av_sync_p95_ms", "packet_recovery_rate", "pipeline_p95_ms",
		"corrupt_ranges", "index_reused", "peak_buffer_bytes",
	} {
		if !strings.Contains(out, key) {
			t.Fatalf("report missing %q:\n%s", key, out)
		}
	}
}

func TestDemoTruncationExitsTwo(t *testing.T) {
	code, out, _ := runCLI(t, "demo", "--seed", "42", "--truncate-at", "4096")
	if code != exitDamaged {
		t.Fatalf("exit = %d, want %d", code, exitDamaged)
	}
	if !strings.Contains(out, "truncate_offset        4096") {
		t.Fatalf("report missing truncation offset:\n%s", out)
	}
}

func TestDemoJSONIsValid(t *testing.T) {
	code, out, errOut := runCLI(t, "demo", "--seed", "42", "--json", "--duration-seconds", "5")
	if code != exitOK {
		t.Fatalf("exit = %d stderr=%s", code, errOut)
	}
	var rep pipeline.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if rep.InputDigest == "" || rep.InputBytes == 0 {
		t.Fatalf("empty report: %+v", rep)
	}
}

func TestDemoIndexRoundTrip(t *testing.T) {
	dir := t.TempDir()
	idx := filepath.Join(dir, "demo.idx")
	code, _, errOut := runCLI(t, "demo", "--seed", "42", "--duration-seconds", "5", "--index-out", idx)
	if code != exitOK {
		t.Fatalf("write index exit = %d stderr=%s", code, errOut)
	}
	if _, err := os.Stat(idx); err != nil {
		t.Fatalf("index not written: %v", err)
	}
	code, out, _ := runCLI(t, "demo", "--seed", "42", "--duration-seconds", "5", "--index-in", idx)
	if code != exitOK {
		t.Fatalf("reuse exit = %d", code)
	}
	if !strings.Contains(out, "index_reused           reused") {
		t.Fatalf("expected reuse:\n%s", out)
	}
	// A different seed changes the input, so the index must be rejected.
	code, out, _ = runCLI(t, "demo", "--seed", "7", "--duration-seconds", "5", "--index-in", idx)
	if code != exitOK {
		t.Fatalf("changed-input exit = %d", code)
	}
	if !strings.Contains(out, "index_reused           rejected") {
		t.Fatalf("expected rejection:\n%s", out)
	}
}

func TestScanCommand(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.mp4")
	code, _, errOut := runCLI(t, "demo", "--seed", "42", "--duration-seconds", "3", "--index-out", path+".idx")
	if code != exitOK {
		t.Fatalf("prep exit = %d stderr=%s", code, errOut)
	}
	// Build a real file through the fixture and scan it.
	data, err := generateSmall()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI(t, "scan", path)
	if code != exitOK {
		t.Fatalf("scan exit = %d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "input_bytes") {
		t.Fatalf("scan report:\n%s", out)
	}
}

func generateSmall() ([]byte, error) {
	return fixture.Demo(fixture.DemoOptions{Seed: 42, DurationSeconds: 3})
}
