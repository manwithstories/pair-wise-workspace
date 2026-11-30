package fixture

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"pairflow/internal/index"
	"pairflow/internal/manifest"
	"pairflow/internal/model"
	"pairflow/internal/report"
	"pairflow/internal/runner"
)

func loadIndex(t *testing.T, path string) (*index.Index, error) {
	t.Helper()
	return index.Load(path)
}

func TestGenerateAllCases(t *testing.T) {
	root := t.TempDir()
	for _, name := range AllCases {
		spec, err := SpecFor(name)
		if err != nil {
			t.Fatal(err)
		}
		playlist, err := Generate(root, spec)
		if err != nil {
			t.Fatalf("generate %s: %v", name, err)
		}
		if _, err := os.Stat(playlist); err != nil {
			t.Fatalf("playlist missing for %s: %v", name, err)
		}
	}
}

func TestCleanCaseHasNoDamage(t *testing.T) {
	root := t.TempDir()
	playlist, _ := Generate(root, mustSpec(t, CaseClean))
	m, _, err := manifest.ParseHLS(playlist)
	if err != nil {
		t.Fatal(err)
	}
	idxPath := filepath.Join(root, "idx.json")
	res, err := runner.Scan(context.Background(), m, idxPath)
	if err != nil {
		t.Fatal(err)
	}
	if res.FirstBad != nil {
		t.Fatalf("clean stream reports damage: %+v", res.FirstBad)
	}
	for _, seg := range res.Index.Segments {
		if len(seg.Issues) != 0 {
			t.Fatalf("clean segment %d has issues: %+v", seg.Index, seg.Issues)
		}
	}
}

func TestWrapDriftCase(t *testing.T) {
	root := t.TempDir()
	playlist, _ := Generate(root, mustSpec(t, CaseWrapDrift))
	m, _, err := manifest.ParseHLS(playlist)
	if err != nil {
		t.Fatal(err)
	}
	res, err := runner.Scan(context.Background(), m, filepath.Join(root, "idx.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Drift must be detected with the expected sign and order of magnitude.
	if res.DriftPPM <= 0 {
		t.Fatalf("drift ppm = %d, want positive", res.DriftPPM)
	}
	// No timestamp regression: wraps must be handled transparently.
	for _, seg := range res.Index.Segments {
		for _, is := range seg.Issues {
			if is.Class == model.IssueTimestampBackwards {
				t.Fatalf("wrap misclassified as backwards: %+v", is)
			}
		}
	}
}

func TestVFRCaseHasUnevenGaps(t *testing.T) {
	root := t.TempDir()
	playlist, _ := Generate(root, mustSpec(t, CaseVFR))
	m, _, err := manifest.ParseHLS(playlist)
	if err != nil {
		t.Fatal(err)
	}
	res, err := runner.Scan(context.Background(), m, filepath.Join(root, "idx.json"))
	if err != nil {
		t.Fatal(err)
	}
	if res.KeyframeP95Ms <= 0 {
		t.Fatal("VFR stream should report positive p95 keyframe gap")
	}
}

func TestTruncatedCaseLocatesBoundary(t *testing.T) {
	root := t.TempDir()
	playlist, _ := Generate(root, mustSpec(t, CaseTruncated))
	m, _, err := manifest.ParseHLS(playlist)
	if err != nil {
		t.Fatal(err)
	}
	res, err := runner.Scan(context.Background(), m, filepath.Join(root, "idx.json"))
	if err != nil {
		t.Fatal(err)
	}
	if res.FirstBad == nil {
		t.Fatal("truncated case must locate a bad packet")
	}
	if res.FirstBad.SegmentIndex != 2 {
		t.Fatalf("bad segment = %d, want 2", res.FirstBad.SegmentIndex)
	}
	if res.FirstBad.Class != model.IssueTruncatedPacket {
		t.Fatalf("class = %s, want truncated_packet", res.FirstBad.Class)
	}
	// Neighbours carry inferred boundary evidence.
	if !hasPropagated(res.Index.Segments[1].Issues) ||
		!hasPropagated(res.Index.Segments[3].Issues) {
		t.Fatal("truncation boundary not propagated to both neighbours")
	}
}

func TestMissingCaseRecordsMissing(t *testing.T) {
	root := t.TempDir()
	playlist, _ := Generate(root, mustSpec(t, CaseMissing))
	m, issues, err := manifest.ParseHLS(playlist)
	if err != nil {
		t.Fatal(err)
	}
	var sawMissing bool
	for _, is := range issues {
		if is.Class == model.IssueMissingSegment && is.SegmentIndex == 1 {
			sawMissing = true
		}
	}
	if !sawMissing {
		t.Fatal("missing segment not reported by parser")
	}
	res, err := runner.Scan(context.Background(), m, filepath.Join(root, "idx.json"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Index.Segments[1].State != model.StateMissing {
		t.Fatalf("seg 1 state = %s, want missing", res.Index.Segments[1].State)
	}
}

func TestResumeAndFullRunSameChecksum(t *testing.T) {
	root := t.TempDir()
	playlist, _ := Generate(root, mustSpec(t, CaseClean))
	m, _, err := manifest.ParseHLS(playlist)
	if err != nil {
		t.Fatal(err)
	}
	idxPath := filepath.Join(root, "idx.json")
	scanRes, err := runner.Scan(context.Background(), m, idxPath)
	if err != nil {
		t.Fatal(err)
	}

	// Interrupted run, then resume into a fresh output directory pair.
	outA := filepath.Join(root, "outA")
	if _, err := runner.Run(context.Background(), scanRes.Index, runner.RunConfig{
		Workers: 2, StopAfter: 2, OutDir: outA, IndexPath: idxPath,
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadIndex(t, idxPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), reloaded, runner.RunConfig{
		Workers: 2, OutDir: outA, IndexPath: idxPath,
	}); err != nil {
		t.Fatal(err)
	}
	sumA, err := report.ComputeSegments(outA)
	if err != nil {
		t.Fatal(err)
	}

	// Full rerun from a freshly built index into a separate directory.
	idxPathB := filepath.Join(root, "idxB.json")
	scanB, err := runner.Scan(context.Background(), m, idxPathB)
	if err != nil {
		t.Fatal(err)
	}
	outB := filepath.Join(root, "outB")
	if _, err := runner.Run(context.Background(), scanB.Index, runner.RunConfig{
		Workers: 4, OutDir: outB, IndexPath: idxPathB,
	}); err != nil {
		t.Fatal(err)
	}
	sumB, err := report.ComputeSegments(outB)
	if err != nil {
		t.Fatal(err)
	}
	if sumA.Segments != sumB.Segments {
		t.Fatalf("checksums differ: resume=%s full=%s", sumA.Segments, sumB.Segments)
	}
	if sumA.SegmentCount != SegmentCount || sumB.SegmentCount != SegmentCount {
		t.Fatalf("counts = %d, %d", sumA.SegmentCount, sumB.SegmentCount)
	}
}

func mustSpec(t *testing.T, name string) Spec {
	t.Helper()
	spec, err := SpecFor(name)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func hasPropagated(issues []model.Issue) bool {
	for _, is := range issues {
		if is.Class == model.IssuePropagated {
			return true
		}
	}
	return false
}
