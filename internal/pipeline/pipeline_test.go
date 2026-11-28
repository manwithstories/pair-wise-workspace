package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"metaaudit/internal/audit"
	"metaaudit/internal/fixture"
)

func generate(t *testing.T, root string, faults map[string]bool) {
	t.Helper()
	if err := fixture.Generate(fixture.Spec{
		Root: root, Variants: 2, Segments: 6, Faults: faults,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFullRunPublishesDeterministicOutput(t *testing.T) {
	root := filepath.Join(t.TempDir(), "run")
	generate(t, root, map[string]bool{
		fixture.FaultTail: true, fixture.FaultCRC: true,
		fixture.FaultIndexGap: true, fixture.FaultPTSReset: true,
	})
	sum, err := Run(context.Background(), Options{Root: root, ClockRate: 90000})
	if err != nil {
		t.Fatalf("faults are recoverable, run should succeed: %v", err)
	}
	if sum.BoundarySkew != 0 {
		t.Fatalf("boundary skew = %d, want 0", sum.BoundarySkew)
	}
	if sum.OutputSHA256 == "" {
		t.Fatal("master output hash missing")
	}
	// Independent recomputation from disk must agree.
	diskSHA, err := audit.FileSHA256(filepath.Join(OutDir(root), "master.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if diskSHA != sum.OutputSHA256 {
		t.Fatalf("recorded %s != disk %s", sum.OutputSHA256, diskSHA)
	}
	// A second full run reproduces the same checksum.
	sum2, err := Run(context.Background(), Options{Root: root, ClockRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	if sum2.OutputSHA256 != sum.OutputSHA256 {
		t.Fatalf("non-deterministic: %s vs %s", sum.OutputSHA256, sum2.OutputSHA256)
	}
}

func TestInterruptThenResumeCompletesAndIsIdempotent(t *testing.T) {
	root := filepath.Join(t.TempDir(), "run")
	generate(t, root, map[string]bool{fixture.FaultCRC: true})

	first, err := Run(context.Background(), Options{
		Root: root, ClockRate: 90000, InterruptAfter: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Committed != 3 || first.OutputSHA256 != "" {
		t.Fatalf("interrupted run wrong: committed=%d sha=%q", first.Committed, first.OutputSHA256)
	}

	resumed, err := Run(context.Background(), Options{
		Root: root, ClockRate: 90000, Resume: true,
	})
	if err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if resumed.BoundarySkew != 0 || resumed.OutputSHA256 == "" {
		t.Fatalf("resume incomplete: %+v", resumed)
	}
	if resumed.Committed != 9 {
		t.Fatalf("resume should process only remaining 9, got %d", resumed.Committed)
	}
	// Repeated resume must not add any commits or change output.
	again, err := Run(context.Background(), Options{Root: root, ClockRate: 90000, Resume: true})
	if err != nil {
		t.Fatal(err)
	}
	if again.Committed != 0 || again.OutputSHA256 != resumed.OutputSHA256 {
		t.Fatalf("repeated resume not idempotent: committed=%d", again.Committed)
	}
}

func TestResumeRefusesChangedInput(t *testing.T) {
	root := filepath.Join(t.TempDir(), "run")
	generate(t, root, map[string]bool{fixture.FaultCRC: true})
	if _, err := Run(context.Background(), Options{
		Root: root, ClockRate: 90000, InterruptAfter: 2,
	}); err != nil {
		t.Fatal(err)
	}
	// Mutate an input segment after the checkpoint was bound.
	target := filepath.Join(root, "v0", "seg5.seg")
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	data[10] ^= 0xFF
	if err := os.WriteFile(target, data, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Run(context.Background(), Options{Root: root, ClockRate: 90000, Resume: true})
	if !IsUnrecoverable(err) {
		t.Fatalf("want unrecoverable input error, got %v", err)
	}
}

func TestVerifyRepeatsAndConfirmsChecksum(t *testing.T) {
	root := filepath.Join(t.TempDir(), "run")
	generate(t, root, map[string]bool{fixture.FaultTail: true})
	rep, err := Verify(root, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.AllMatch || rep.Repeat != 2 {
		t.Fatalf("verify report wrong: %+v", rep)
	}
	diskSHA, _ := audit.FileSHA256(filepath.Join(OutDir(root), "master.m3u8"))
	if rep.MasterSHA256 != diskSHA {
		t.Fatal("verify checksum disagrees with disk")
	}
}

func TestBlockingSkewReturnsSentinel(t *testing.T) {
	root := filepath.Join(t.TempDir(), "run")
	// Hand-build two variants whose only segments have different durations.
	for _, pl := range []struct{ dir, body string }{
		{"v0", "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:2.000,\na.seg\n#EXT-X-ENDLIST\n"},
		{"v1", "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:4.000,\nb.seg\n#EXT-X-ENDLIST\n"},
	} {
		if err := os.MkdirAll(filepath.Join(root, pl.dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, pl.dir, "index.m3u8"),
			[]byte(pl.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=500000\nv0/index.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=900000\nv1/index.m3u8\n"
	if err := os.WriteFile(filepath.Join(root, "master.m3u8"), []byte(master), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "v0", "a.seg"),
		validSeg(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "v1", "b.seg"),
		validSeg(), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Run(context.Background(), Options{Root: root, ClockRate: 90000})
	if !errors.Is(err, errBoundary) {
		t.Fatalf("want errBoundary, got %v", err)
	}
}
