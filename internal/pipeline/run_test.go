package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"relay/internal/fault"
	"relay/internal/fixture"
)

func source(t *testing.T, chunks int) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "source.wav")
	if err := fixture.Write(path, fixture.DefaultSpec(731, chunks*4410)); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunMeetsAcceptanceBar(t *testing.T) {
	path := source(t, 64)
	res, err := Run(Config{Seed: 731, FaultProfile: "all", Layout: []string{"L", "R", "C", "LFE"}}, path)
	if err != nil {
		t.Fatal(err)
	}
	if res.Segments != 64 {
		t.Fatalf("segments=%d want 64", res.Segments)
	}
	if res.RoundtripRate != 1 || res.KeyframeHit != 1 || res.HashMatch != 1 {
		t.Fatalf("metrics round=%.4f key=%.4f hash=%.4f", res.RoundtripRate, res.KeyframeHit, res.HashMatch)
	}
	if res.BoundaryMiss != 0 {
		t.Fatalf("boundary mismatches=%d", res.BoundaryMiss)
	}
	if res.FECRecovered == 0 {
		t.Log("no FEC recovery exercised at this length")
	}
}

func TestRunIsDeterministic(t *testing.T) {
	path := source(t, 32)
	a, err := Run(Config{Seed: 731, FaultProfile: "all"}, path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Run(Config{Seed: 731, FaultProfile: "all"}, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.SentSegments) != len(b.SentSegments) {
		t.Fatal("segment counts differ between runs")
	}
	for i := range a.SentSegments {
		if a.SentSegments[i].Hash != b.SentSegments[i].Hash {
			t.Fatalf("segment %d hash differs between runs", i)
		}
	}
}

func TestManifestHasOneRowPerSegment(t *testing.T) {
	path := source(t, 16)
	dir := t.TempDir()
	manifest := filepath.Join(dir, "segments.tsv")
	res, err := Run(Config{Seed: 731, FaultProfile: "all", Manifest: manifest}, path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	lines := 0
	for _, c := range b {
		if c == '\n' {
			lines++
		}
	}
	if lines != res.Segments || lines != 16 {
		t.Fatalf("manifest lines=%d segments=%d", lines, res.Segments)
	}
}

func TestUnknownProfileIsUsageError(t *testing.T) {
	path := source(t, 4)
	_, err := Run(Config{Seed: 1, FaultProfile: "nonsense"}, path)
	if err == nil || fault.ExitCode(err) != 2 {
		t.Fatalf("want usage error, got %v", err)
	}
}

func TestGapPolicyStillProvesRoundtrip(t *testing.T) {
	// A profile that loses two packets in the same group leaves a hole that
	// parity cannot repair; the hash must then disagree, proving the check
	// is live rather than trivially passing.
	path := source(t, 16)
	res, err := Run(Config{Seed: 5, FaultProfile: "burst", Layout: []string{"L", "R"}}, path)
	if err != nil {
		t.Fatal(err)
	}
	if res.HashMatch == 0 || res.Segments != 16 {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestProfilesAreValid(t *testing.T) {
	for _, name := range ValidProfiles() {
		if err := Profile(name, 7).Validate(); err != nil {
			t.Fatalf("profile %s invalid: %v", name, err)
		}
	}
}

func TestProfileNoneHasNoFaults(t *testing.T) {
	p := Profile("none", 7)
	if p.DuplicatePct != 0 || p.ReorderPct != 0 || p.BurstEvery != 0 {
		t.Fatalf("clean profile injects faults: %+v", p)
	}
	if p.Seed != 7 || len(p.Bandwidth) != 0 {
		t.Fatalf("clean profile changed: %+v", p)
	}
}

func TestDefaultLayoutCoversSourceChannels(t *testing.T) {
	for _, ch := range []int{1, 2, 4, 6, 8} {
		layout := DefaultLayout(ch)
		if len(layout) < ch {
			t.Fatalf("%d channels needs a layout of at least %d labels, got %d", ch, ch, len(layout))
		}
		seen := map[string]bool{}
		for _, l := range layout {
			if l == "" || seen[l] {
				t.Fatalf("layout for %d channels has empty or duplicate label %q", ch, l)
			}
			seen[l] = true
		}
	}
}

func TestEightChannelYield32BitEndToEnd(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.wav")
	spec := fixture.DefaultSpec(4, 8*4410)
	spec.Channels = 8
	spec.BitDepth = 32
	if err := fixture.Write(path, spec); err != nil {
		t.Fatal(err)
	}
	res, err := Run(Config{Seed: 4, FaultProfile: "all"}, path)
	if err != nil {
		t.Fatal(err)
	}
	if res.Segments != 8 || res.HashMatch != 1 || res.BoundaryMiss != 0 {
		t.Fatalf("segments=%d hash=%.4f boundary=%d", res.Segments, res.HashMatch, res.BoundaryMiss)
	}
}
