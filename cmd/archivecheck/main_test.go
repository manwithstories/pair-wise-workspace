package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestExitCodesForArguments(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"no args", nil, exitInvalid},
		{"unknown command", []string{"bogus"}, exitInvalid},
		{"demo missing out", []string{"demo"}, exitInvalid},
		{"demo bad fault-set", []string{"demo", "--out", t.TempDir(), "--fault-set", "weird"}, exitInvalid},
		{"demo bad tracks", []string{"demo", "--out", t.TempDir(), "--tracks", "0"}, exitInvalid},
		{"demo bad queue", []string{"demo", "--out", t.TempDir(), "--queue", "0"}, exitInvalid},
		{"verify missing bundle", []string{"verify"}, exitInvalid},
		{"verify missing dir", []string{"verify", "--bundle", "/nonexistent-xyz"}, exitIO},
		{"help", []string{"help"}, exitPass},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, _, _ := runCLI(t, c.args...)
			if code != c.want {
				t.Fatalf("%v: code=%d want %d", c.args, code, c.want)
			}
		})
	}
}

func TestDemoSmallPassesAndVerifies(t *testing.T) {
	if testing.Short() {
		t.Skip("demo integration")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "run")
	code, stdout, stderr := runCLI(t, "demo", "--seed", "3", "--tracks", "4",
		"--frames", "60", "--queue", "2", "--segment-frames", "10",
		"--slow-consumer", "0s", "--fault-set", "all", "--out", out)
	if code != exitPass {
		t.Fatalf("demo code=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	for _, want := range []string{
		"roundtrip=100.00%(60/60)",
		"segment_hash=100.00%(6/6)",
		"fault_cases=4",
		"quarantined=2",
		"rerun_digest=match",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout missing %q\n%s", want, stdout)
		}
	}
	code, vout, verr := runCLI(t, "verify", "--bundle", out)
	if code != exitPass {
		t.Fatalf("verify code=%d err=%s out=%s", code, verr, vout)
	}
	if !strings.Contains(vout, "verify result=PASS") {
		t.Fatalf("verify output: %s", vout)
	}
}

func TestDemoDeterministicAcrossRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("demo integration")
	}
	dir := t.TempDir()
	args := func(out string) []string {
		return []string{"demo", "--seed", "11", "--tracks", "3", "--frames", "40",
			"--queue", "2", "--segment-frames", "10", "--slow-consumer", "0s",
			"--fault-set", "all", "--out", out}
	}
	code, a, stderr := runCLI(t, args(filepath.Join(dir, "a"))...)
	_ = a
	if code != exitPass {
		t.Fatalf("run a: %d %s", code, stderr)
	}
	code, _, stderr = runCLI(t, args(filepath.Join(dir, "b"))...)
	if code != exitPass {
		t.Fatalf("run b: %d %s", code, stderr)
	}
	// Compare the on-disk rerun fingerprints via verify.
	_, va, _ := runCLI(t, "verify", "--bundle", filepath.Join(dir, "a"))
	_, vb, _ := runCLI(t, "verify", "--bundle", filepath.Join(dir, "b"))
	if digestOf(t, va) != digestOf(t, vb) {
		t.Fatalf("nondeterministic: %s vs %s", digestOf(t, va), digestOf(t, vb))
	}
}

func lineWith(t *testing.T, s, prefix string) string {
	t.Helper()
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

func digestOf(t *testing.T, verifyOut string) string {
	t.Helper()
	line := lineWith(t, verifyOut, "verify digest=")
	if line == "" {
		t.Fatalf("no digest in %q", verifyOut)
	}
	return line
}

func TestVerifyDetectsTamperedSegment(t *testing.T) {
	if testing.Short() {
		t.Skip("demo integration")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "run")
	code, _, stderr := runCLI(t, "demo", "--seed", "5", "--tracks", "2", "--frames", "20",
		"--queue", "1", "--segment-frames", "10", "--fault-set", "all", "--out", out)
	if code != exitPass {
		t.Fatalf("demo: %d %s", code, stderr)
	}
	seg := filepath.Join(out, "segments", "0000.dat")
	data, err := os.ReadFile(seg)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 0xff
	if err := os.WriteFile(seg, data, 0o644); err != nil {
		t.Fatal(err)
	}
	code, vout, _ := runCLI(t, "verify", "--bundle", out)
	if code != exitMismatch {
		t.Fatalf("tampered verify code=%d out=%s", code, vout)
	}
	if !strings.Contains(vout, "result=MISMATCH") {
		t.Fatalf("missing mismatch: %s", vout)
	}
}

func TestDemoRerunSameBundleIsIdempotent(t *testing.T) {
	if testing.Short() {
		t.Skip("demo integration")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "run")
	args := []string{"demo", "--seed", "9", "--tracks", "2", "--frames", "30",
		"--queue", "2", "--segment-frames", "10", "--slow-consumer", "0s",
		"--fault-set", "all", "--out", out}
	if code, _, stderr := runCLI(t, args...); code != exitPass {
		t.Fatalf("first run: %d %s", code, stderr)
	}
	code, stdout, stderr := runCLI(t, args...)
	if code != exitPass {
		t.Fatalf("second run: %d %s\n%s", code, stderr, stdout)
	}
	if !strings.Contains(stdout, "resume: verified") {
		t.Fatalf("second run did not resume verified segments:\n%s", stdout)
	}
	if !strings.Contains(stdout, "rerun_digest=match") {
		t.Fatalf("second run digest mismatch:\n%s", stdout)
	}
	if code, vout, _ := runCLI(t, "verify", "--bundle", out); code != exitPass {
		t.Fatalf("verify after rerun: %d\n%s", code, vout)
	}
}
