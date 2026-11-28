package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/clearliu/archivectl/internal/fixture"
)

// runCLI invokes the command with captured output and returns exit code+stdout.
func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// genFixtures writes the demo fixture sets once per test and returns the dir.
func genFixtures(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := fixture.Generate(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFixturesCommand(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fx")
	code, out, _ := runCLI(t, "fixtures", "--out", dir)
	if code != 0 {
		t.Fatalf("exit=%d out=%s", code, out)
	}
	for _, name := range []string{"clean", "damaged", "unrecoverable", "invalid"} {
		if _, err := os.Stat(filepath.Join(dir, name, "manifest.json")); err != nil {
			t.Fatalf("fixture %s missing: %v", name, err)
		}
	}
}

func TestRestoreCleanSuccess(t *testing.T) {
	fx := genFixtures(t)
	out := filepath.Join(t.TempDir(), "clean-out")
	code, stdout, stderr := runCLI(t, "restore", "--input", filepath.Join(fx, "clean"), "--out", out, "--profile", "pcm48-24-4")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr)
	}
	for _, want := range []string{
		"target_bps=4608000", "actual_bps=4608000", "bitrate_delta_pct=0.00",
		"clip_frames=0", "manifest_error_us=0",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("summary missing %q:\n%s", want, stdout)
		}
	}
	// recovered_frames must be zero for a clean set; check the numeric line.
	if !strings.Contains(stdout, "recovered_frames=0") {
		t.Fatalf("clean set must recover nothing:\n%s", stdout)
	}
	for _, name := range []string{"master.wav", "manifest.json", JournalName} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Fatalf("%s missing: %v", name, err)
		}
	}
	if code, _, _ := runCLI(t, "verify", "--out", out); code != 0 {
		t.Fatalf("verify exit=%d", code)
	}
}

func TestRestoreInterruptResumeVerify(t *testing.T) {
	fx := genFixtures(t)
	out := filepath.Join(t.TempDir(), "damaged-out")
	code, stdout, _ := runCLI(t, "restore", "--input", filepath.Join(fx, "damaged"), "--out", out,
		"--profile", "pcm48-24-4", "--stop-after", "prepared")
	if code != 75 {
		t.Fatalf("want exit 75, got %d\n%s", code, stdout)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("interrupted run must not publish a deliverable")
	}
	code, rout, rerr := runCLI(t, "resume", "--out", out)
	if code != 0 {
		t.Fatalf("resume exit=%d stderr=%s", code, rerr)
	}
	if !strings.Contains(rout, "recovered_frames=6000") {
		t.Fatalf("resume summary missing recovered frames:\n%s", rout)
	}
	if code, _, _ := runCLI(t, "verify", "--out", out); code != 0 {
		t.Fatalf("verify after resume failed")
	}
}

func TestRestoreUnrecoverableConflict(t *testing.T) {
	fx := genFixtures(t)
	out := filepath.Join(t.TempDir(), "unrec-out")
	code, _, stderr := runCLI(t, "restore", "--input", filepath.Join(fx, "unrecoverable"), "--out", out, "--profile", "pcm48-24-4")
	if code != 3 {
		t.Fatalf("want exit 3, got %d stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "checksum mismatch") || !strings.Contains(stderr, "byte_offset=") {
		t.Fatalf("conflict must explain the reason and offset:\n%s", stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("a refused run must not publish anything")
	}
}

func TestRestoreInvalidFormat(t *testing.T) {
	fx := genFixtures(t)
	out := filepath.Join(t.TempDir(), "inv-out")
	code, _, stderr := runCLI(t, "restore", "--input", filepath.Join(fx, "invalid"), "--out", out, "--profile", "pcm48-24-4")
	if code != 2 {
		t.Fatalf("want exit 2, got %d stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "byte_offset=20") {
		t.Fatalf("format error must carry the byte offset:\n%s", stderr)
	}
}

func TestDeterministicRerun(t *testing.T) {
	fx := genFixtures(t)
	a := filepath.Join(t.TempDir(), "a")
	b := filepath.Join(t.TempDir(), "b")
	for _, out := range []string{a, b} {
		if code, _, stderr := runCLI(t, "restore", "--input", filepath.Join(fx, "damaged"), "--out", out, "--profile", "pcm48-24-4"); code != 0 {
			t.Fatalf("restore exit=%d: %s", code, stderr)
		}
	}
	ma, _ := os.ReadFile(filepath.Join(a, "master.wav"))
	mb, _ := os.ReadFile(filepath.Join(b, "master.wav"))
	if !bytes.Equal(ma, mb) {
		t.Fatal("master.wav differs between identical runs")
	}
	ja, _ := os.ReadFile(filepath.Join(a, "manifest.json"))
	jb, _ := os.ReadFile(filepath.Join(b, "manifest.json"))
	if !bytes.Equal(ja, jb) {
		t.Fatal("manifest.json differs between identical runs")
	}
}

func TestVerifyDetectsTamper(t *testing.T) {
	fx := genFixtures(t)
	out := filepath.Join(t.TempDir(), "tamper")
	if code, _, stderr := runCLI(t, "restore", "--input", filepath.Join(fx, "clean"), "--out", out, "--profile", "pcm48-24-4"); code != 0 {
		t.Fatalf("restore failed: %s", stderr)
	}
	master := filepath.Join(out, "master.wav")
	b, _ := os.ReadFile(master)
	b[len(b)-1] ^= 0xff
	os.WriteFile(master, b, 0o644)
	if code, _, _ := runCLI(t, "verify", "--out", out); code != 4 {
		t.Fatalf("want exit 4 on tamper, got %d", code)
	}
}

func TestResumeWithoutStage(t *testing.T) {
	code, _, _ := runCLI(t, "resume", "--out", filepath.Join(t.TempDir(), "nothing"))
	if code != 3 {
		t.Fatalf("resume without a stage must be a conflict (3), got %d", code)
	}
}

func TestUsageErrors(t *testing.T) {
	if code, _, _ := runCLI(t); code != 2 {
		t.Fatalf("no args want 2, got %d", code)
	}
	if code, _, _ := runCLI(t, "bogus"); code != 2 {
		t.Fatalf("unknown command want 2, got %d", code)
	}
	if code, _, _ := runCLI(t, "restore", "--out", "x"); code != 2 {
		t.Fatalf("missing --input want 2, got %d", code)
	}
	if code, _, _ := runCLI(t, "restore", "--input", "x", "--out", "y", "--profile", "nope"); code != 2 {
		t.Fatalf("bad profile want 2, got %d", code)
	}
}
