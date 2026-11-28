package demo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"relayforge/internal/flow"
	"relayforge/internal/manifest"
	"relayforge/internal/timebase"
)

func TestGenerateCleanBundleParses(t *testing.T) {
	root := t.TempDir()
	spec := DefaultSpec(CaseClean)
	b, err := Generate(root, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Tasks) != spec.Segments*spec.Renditions {
		t.Fatalf("tasks = %d, want %d", len(b.Tasks), spec.Segments*spec.Renditions)
	}
	hlsRes, err := manifest.ParseHLSFile(root, b.EntryHLS, manifest.HLSOptions{})
	if err != nil {
		t.Fatalf("HLS parse: %v", err)
	}
	if len(hlsRes.Renditions) != spec.Renditions {
		t.Fatalf("HLS renditions = %d, want %d", len(hlsRes.Renditions), spec.Renditions)
	}
	for _, r := range hlsRes.Renditions {
		if len(r.Segments) != spec.Segments {
			t.Errorf("%s has %d segments, want %d", r.ID, len(r.Segments), spec.Segments)
		}
		if r.Segments[1].Start != timebase.Instant(SegmentDuration) {
			t.Errorf("%s segment 1 start = %d, want %d", r.ID, r.Segments[1].Start, SegmentDuration)
		}
	}
	dashRends, warnings, err := manifest.ParseDASHFile(root, b.EntryDASH, manifest.DefaultLimits())
	if err != nil {
		t.Fatalf("DASH parse: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("DASH warnings: %v", warnings)
	}
	if len(dashRends) != spec.Renditions {
		t.Fatalf("DASH renditions = %d, want %d", len(dashRends), spec.Renditions)
	}
	for _, r := range dashRends {
		if len(r.Segments) != spec.Segments {
			t.Errorf("DASH %s has %d segments, want %d", r.ID, len(r.Segments), spec.Segments)
		}
		if !strings.HasSuffix(r.Segments[0].URI, "seg-00000.m4s") {
			t.Errorf("unexpected URI %q", r.Segments[0].URI)
		}
		if r.Segments[1].Start != timebase.Instant(SegmentDuration) {
			t.Errorf("DASH %s segment 1 start = %d, want %d", r.ID, r.Segments[1].Start, SegmentDuration)
		}
	}
}

func TestGenerateIsDeterministic(t *testing.T) {
	spec := DefaultSpec(CaseClean)
	rootA, rootB := t.TempDir(), t.TempDir()
	a, err := Generate(rootA, spec)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate(rootB, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Entries) != len(b.Entries) || len(a.Entries) == 0 {
		t.Fatalf("entry counts %d vs %d", len(a.Entries), len(b.Entries))
	}
	for i := range a.Entries {
		if a.Entries[i] != b.Entries[i] {
			t.Fatalf("entry %d differs: %s vs %s", i, a.Entries[i], b.Entries[i])
		}
		fa, err := os.ReadFile(filepath.Join(rootA, filepath.FromSlash(a.Entries[i])))
		if err != nil {
			t.Fatal(err)
		}
		fb, err := os.ReadFile(filepath.Join(rootB, filepath.FromSlash(b.Entries[i])))
		if err != nil {
			t.Fatal(err)
		}
		if string(fa) != string(fb) {
			t.Fatalf("file %s differs between runs", a.Entries[i])
		}
	}
}

func TestGenerateCorruptCaseIsolatesFaults(t *testing.T) {
	root := t.TempDir()
	spec := DefaultSpec(CaseCorrupt)
	spec.Segments = 48 // the skewed MPD needs enough slots for the drift
	b, err := Generate(root, spec)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"hls-seq-duplicate": true, "segment-missing": true, "hls-truncated": true,
		"align-skew": true, "dash-non-integer-timescale": true, "queue-backpressure": true,
	}
	if len(b.Corrupt) != len(want) {
		t.Fatalf("injected %d faults, want %d: %v", len(b.Corrupt), len(want), b.Corrupt)
	}
	for _, f := range b.Corrupt {
		if !want[f.Code] {
			t.Errorf("unexpected injected fault %q", f.Code)
		}
		delete(want, f.Code)
	}
	// The main entry points still parse: corruption is isolated.
	if _, err := manifest.ParseHLSFile(root, b.EntryHLS, manifest.HLSOptions{}); err != nil {
		t.Fatalf("HLS entry must survive injected faults: %v", err)
	}
	if _, _, err := manifest.ParseDASHFile(root, b.EntryDASH, manifest.DefaultLimits()); err != nil {
		t.Fatalf("DASH entry must survive injected faults: %v", err)
	}
	// The broken side files must be rejected.
	if _, _, err := manifest.ParseDASHFile(root, "dash/broken-zero-timescale.mpd", manifest.DefaultLimits()); err == nil {
		t.Fatal("zero-timescale MPD accepted")
	}
	// The non-integer timescale fixture must PARSE: it exercises rounding, not
	// rejection, and its timestamps must equal exact per-slot rounding.
	if len(b.BoundaryFiles) != 1 {
		t.Fatalf("boundary files = %v, want one", b.BoundaryFiles)
	}
	rends, _, err := manifest.ParseDASHFile(root, b.BoundaryFiles[0], manifest.DefaultLimits())
	if err != nil {
		t.Fatalf("boundary MPD rejected: %v", err)
	}
	if len(rends[0].Segments) != spec.Segments {
		t.Fatalf("boundary MPD segments = %d, want %d", len(rends[0].Segments), spec.Segments)
	}
	if _, err := manifest.ParseHLSFile(root, "hls/truncated-"+b.Renditions[len(b.Renditions)-1]+".m3u8", manifest.HLSOptions{}); err == nil {
		t.Fatal("truncated playlist accepted")
	}
	// The deleted segment must fail verification while its siblings pass.
	res, err := flow.VerifySegments(b.Tasks, flow.VerifyOptions{Queue: 4})
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 1 {
		t.Fatalf("failed = %d, want exactly the deleted segment", res.Failed)
	}
	if res.Faults[0].Code != "segment-missing" {
		t.Errorf("fault code = %q, want segment-missing", res.Faults[0].Code)
	}
}

func TestGenerateRecoverCaseSchedulesLosses(t *testing.T) {
	root := t.TempDir()
	spec := DefaultSpec(CaseRecover)
	b, err := Generate(root, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.LossSchedule) != 12 {
		t.Fatalf("losses scheduled = %d, want 12", len(b.LossSchedule))
	}
	exhausted := 0
	for rel, n := range b.LossSchedule {
		switch n {
		case 1:
		case spec.Retries + 1:
			exhausted++
		default:
			t.Errorf("%s loses %d attempts", rel, n)
		}
	}
	if exhausted != 1 {
		t.Fatalf("exhausted losses = %d, want exactly 1 (the unrecoverable example)", exhausted)
	}
}

func TestSpecValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec Spec
	}{
		{"bad case", Spec{Case: "nope"}},
		{"negative retries", Spec{Case: CaseClean, Retries: -1}},
		{"too many losses", Spec{Case: CaseRecover, Losses: 99, Segments: 12}},
	} {
		if _, err := tc.spec.Normalized(); err == nil {
			t.Errorf("%s: validation accepted", tc.name)
		}
	}
}

func TestRenditionNamesIncludeAudio(t *testing.T) {
	s := Spec{Case: CaseClean, Renditions: 3}
	names := s.RenditionNames()
	want := []string{"v2", "v1", AudioRendition}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("names = %v, want %v", names, want)
	}
	if trackFor(AudioRendition) != "audio" {
		t.Error("audio rendition classified as video")
	}
	single := Spec{Case: CaseClean, Renditions: 1}.RenditionNames()
	if strings.Join(single, ",") != "v1" {
		t.Fatalf("single-rendition names = %v, want [v1]", single)
	}
}
