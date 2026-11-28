package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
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

// TestVerifyIndependentCatchesConsistentIndexTamper proves the independent
// recompute from source manifests is what catches a bundle whose index and
// segment digests agree with each other but not with the restored pixels.
func TestVerifyIndependentCatchesConsistentIndexTamper(t *testing.T) {
	if testing.Short() {
		t.Skip("demo integration")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "run")
	code, _, stderr := runCLI(t, "demo", "--seed", "8", "--tracks", "3", "--frames", "30",
		"--queue", "2", "--segment-frames", "10", "--fault-set", "all", "--out", out)
	if code != exitPass {
		t.Fatalf("demo: %d %s", code, stderr)
	}
	// Rewrite the first segment with same length but different bytes, then
	// update the index digest and size to match so self-consistency holds.
	seg := filepath.Join(out, "segments", "0000.dat")
	data, err := os.ReadFile(seg)
	if err != nil {
		t.Fatal(err)
	}
	for i := range data {
		data[i] ^= 0x5a
	}
	if err := os.WriteFile(seg, data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	idxPath := filepath.Join(out, "index", "segments.jsonl")
	raw, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	lines[0] = strings.Replace(lines[0], `"sha256":"`+firstSHA(t, lines[0])+`"`,
		`"sha256":"`+hex.EncodeToString(sum[:])+`"`, 1)
	lines[0] = strings.Replace(lines[0], `"bytes":`+firstBytes(t, lines[0]),
		`"bytes":`+itoa(len(data)), 1)
	if err := os.WriteFile(idxPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, vout, _ := runCLI(t, "verify", "--bundle", out)
	if code != exitMismatch {
		t.Fatalf("consistent tamper not caught: code=%d\n%s", code, vout)
	}
	if !strings.Contains(vout, "independent segment 0000 MISMATCH") {
		t.Fatalf("independent check silent:\n%s", vout)
	}
}

func firstSHA(t *testing.T, line string) string {
	t.Helper()
	const key = `"sha256":"`
	i := strings.Index(line, key)
	if i < 0 {
		t.Fatalf("no sha256 in %s", line)
	}
	rest := line[i+len(key):]
	return rest[:strings.Index(rest, `"`)]
}

func firstBytes(t *testing.T, line string) string {
	t.Helper()
	const key = `"bytes":`
	i := strings.Index(line, key)
	if i < 0 {
		t.Fatalf("no bytes in %s", line)
	}
	rest := line[i+len(key):]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	return rest[:end]
}

func itoa(n int) string { return strconv.Itoa(n) }
