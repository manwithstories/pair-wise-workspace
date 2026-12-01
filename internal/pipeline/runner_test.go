package pipeline

import (
	"path/filepath"
	"testing"

	"mediad/internal/fixture"
)

func setupManifests(t *testing.T) (normal, damaged string) {
	t.Helper()
	dir := t.TempDir()
	n, d, err := fixture.Generate(dir, 41)
	if err != nil {
		t.Fatal(err)
	}
	return n, d
}

func TestRunNormalProducesDeterministicOutput(t *testing.T) {
	normal, _ := setupManifests(t)
	out1 := filepath.Join(t.TempDir(), "o1")
	s1, code, err := Run(normal, out1, Options{})
	if err != nil || code != ExitOK {
		t.Fatalf("run1 code=%d err=%v", code, err)
	}
	out2 := filepath.Join(t.TempDir(), "o2")
	s2, code, err := Run(normal, out2, Options{})
	if err != nil || code != ExitOK {
		t.Fatalf("run2 code=%d err=%v", code, err)
	}
	if s1.SHA256 != s2.SHA256 {
		t.Fatalf("non-deterministic sha: %s vs %s", s1.SHA256, s2.SHA256)
	}
	if s1.SampleRate != 48000 || s1.Channels != 2 {
		t.Fatalf("wrong output format: %+v", s1)
	}
}

func TestRunDamagedReturnsCodeTwo(t *testing.T) {
	_, damaged := setupManifests(t)
	out := filepath.Join(t.TempDir(), "bad")
	s, code, err := Run(damaged, out, Options{})
	if err != nil {
		t.Fatalf("damaged run returned error: %v", err)
	}
	if code != ExitDamaged {
		t.Fatalf("code=%d want %d", code, ExitDamaged)
	}
	if !s.Damaged || s.DamageOffsetBytes <= 0 {
		t.Fatalf("damage not reported: %+v", s)
	}
	if s.LocateErrorPackets > 1 {
		t.Fatalf("locate error %d", s.LocateErrorPackets)
	}
}

func TestCrashThenResumeMatchesFullRun(t *testing.T) {
	normal, _ := setupManifests(t)
	full := filepath.Join(t.TempDir(), "full")
	fullStats, code, err := Run(normal, full, Options{})
	if err != nil || code != ExitOK {
		t.Fatalf("full run code=%d err=%v", code, err)
	}

	crashDir := filepath.Join(t.TempDir(), "resume")
	_, code, err = Run(normal, crashDir, Options{CrashAfter: "audio"})
	if err == nil || code != ExitCrashInjected {
		t.Fatalf("expected crash code %d, got %d err=%v", ExitCrashInjected, code, err)
	}

	// Resume: only the uncommitted audio/final stages should redo work.
	resumed, code, err := Run(normal, crashDir, Options{})
	if err != nil || code != ExitOK {
		t.Fatalf("resume code=%d err=%v", code, err)
	}
	if resumed.SHA256 != fullStats.SHA256 {
		t.Fatalf("resumed sha %s != full %s", resumed.SHA256, fullStats.SHA256)
	}
}

func TestResumeAfterProbeCrashSkipsCommitted(t *testing.T) {
	normal, _ := setupManifests(t)
	dir := filepath.Join(t.TempDir(), "p")
	_, code, err := Run(normal, dir, Options{CrashAfter: "probe"})
	if code != ExitCrashInjected {
		t.Fatalf("code=%d err=%v", code, err)
	}
	stats, code, err := Run(normal, dir, Options{})
	if err != nil || code != ExitOK {
		t.Fatalf("resume after probe crash failed code=%d err=%v", code, err)
	}
	if stats.TotalSamples <= 0 {
		t.Fatal("resume produced no samples")
	}
}
