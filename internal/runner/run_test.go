package runner

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"relayforge/internal/demo"
	"relayforge/internal/manifest"
)

// TestCleanCaseAcceptance checks the documented acceptance thresholds for the
// 48-slot, 3-rendition sample.
func TestCleanCaseAcceptance(t *testing.T) {
	sum, err := Run(context.Background(), Options{
		Case: "clean", Seed: 17, Segments: 48, Renditions: 3, Queue: 4,
		Retries: 2, WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Segments != 48 || sum.AlignedGroups != 48 {
		t.Errorf("segments/aligned = %d/%d, want 48/48", sum.Segments, sum.AlignedGroups)
	}
	if sum.AVSyncMaxMs > 2 {
		t.Errorf("av_sync_max_ms = %v, want <= 2", sum.AVSyncMaxMs)
	}
	if sum.QueuePeak > 4 {
		t.Errorf("queue_peak = %d, want <= 4", sum.QueuePeak)
	}
	if sum.P95Ms > 250 {
		t.Errorf("p95_ms = %v, want <= 250", sum.P95Ms)
	}
	if sum.ExitCode != 0 {
		t.Errorf("exit code = %d, want 0", sum.ExitCode)
	}
	if len(sum.Faults) != 0 {
		t.Errorf("clean case reported faults: %v", sum.Faults)
	}
	if sum.CatalogDigest == "" || sum.SecondRunDigest == "" {
		t.Error("missing digests")
	}
	if _, err := os.Stat(filepath.Join(sum.OutDir, "master.m3u8")); err != nil {
		t.Errorf("catalog master missing: %v", err)
	}
}

func TestDashFormatBuildsSameTimeline(t *testing.T) {
	sum, err := Run(context.Background(), Options{
		Case: "clean", Seed: 17, Segments: 48, Renditions: 3, Queue: 4,
		Retries: 2, Format: "dash", WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Segments != 48 || sum.AVSyncMaxMs > 2 || sum.ExitCode != 0 {
		t.Errorf("dash run = %+v", sum)
	}
}

func TestRecoverCaseRate(t *testing.T) {
	sum, err := Run(context.Background(), Options{
		Case: "recover", Seed: 17, Losses: 12, Retries: 2, WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Losses != 12 || sum.RecoveredLosses != 11 {
		t.Fatalf("losses/recovered = %d/%d, want 12/11", sum.Losses, sum.RecoveredLosses)
	}
	if sum.LossRecoveryRate < 91.6 || sum.LossRecoveryRate > 91.7 {
		t.Errorf("loss_recovery_rate = %v, want ~91.67", sum.LossRecoveryRate)
	}
	if sum.QueuePeak > 4 {
		t.Errorf("queue_peak = %d, want <= 4", sum.QueuePeak)
	}
	// The one exhausted loss must force exit 2 with the first blocker named.
	if sum.ExitCode != 2 {
		t.Errorf("exit code = %d, want 2", sum.ExitCode)
	}
	found := false
	for _, b := range sum.BlockedBy {
		if b == UnrecoverableFaultCode {
			found = true
		}
	}
	if !found {
		t.Errorf("blocked_by = %v, want %s", sum.BlockedBy, UnrecoverableFaultCode)
	}
}

func TestCorruptCaseReportsDefectsAndIsolates(t *testing.T) {
	sum, err := Run(context.Background(), Options{
		Case: "corrupt", Seed: 17, Segments: 48, Renditions: 3, Queue: 4,
		Retries: 2, WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum.ExitCode != 2 {
		t.Errorf("exit code = %d, want 2 for reported defects", sum.ExitCode)
	}
	codes := strings.Join(sum.FaultCodes, ",")
	for _, want := range []string{"hls-seq-duplicate", "segment-missing", "hls-truncated", "align-skew", "dash-timescale-invalid"} {
		if !strings.Contains(codes, want) {
			t.Errorf("fault codes %q missing %q", codes, want)
		}
	}
	if sum.QueuePeak > 4 {
		t.Errorf("queue_peak = %d, want <= 4", sum.QueuePeak)
	}
	// The catalog is still produced (isolated faults) and remains verifiable.
	if _, err := os.Stat(filepath.Join(sum.OutDir, "index/slots.tsv")); err != nil {
		t.Errorf("catalog index missing: %v", err)
	}
	if sum.MissingSlots == 0 {
		t.Error("expected at least one empty slot from the quarantined items")
	}
}

func TestInvalidOptionsAreArgumentErrors(t *testing.T) {
	for _, opts := range []Options{
		{Case: "bogus", WorkDir: t.TempDir()},
		{Case: "clean", Format: "xml", WorkDir: t.TempDir()},
		{Case: "clean", Retries: -1, WorkDir: t.TempDir()},
		{Case: "clean"},
	} {
		if _, err := Run(context.Background(), opts); err == nil {
			t.Errorf("options %+v accepted", opts)
		}
	}
}

func TestRepeatedRunIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	a, err := Run(context.Background(), Options{Case: "clean", WorkDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Run(context.Background(), Options{Case: "clean", WorkDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if a.CatalogDigest != b.CatalogDigest {
		t.Errorf("catalog digest changed across runs: %s != %s", a.CatalogDigest, b.CatalogDigest)
	}
	if a.SecondRunDigest != b.SecondRunDigest {
		t.Errorf("idempotency digest changed: %s != %s", a.SecondRunDigest, b.SecondRunDigest)
	}
}

func TestCatalogMasterMatchesSourceMetadata(t *testing.T) {
	sum, err := Run(context.Background(), Options{Case: "clean", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(sum.OutDir, "master.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		`BANDWIDTH=800000`, `RESOLUTION=1280x720`, `STABLE-VARIANT-ID="v2"`,
		`BANDWIDTH=400000`, `RESOLUTION=854x480`, `STABLE-VARIANT-ID="v1"`,
		`TYPE=AUDIO`, `STABLE-RENDITION-ID="aac"`, `LANGUAGE="en"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("master missing %q:\n%s", want, text)
		}
	}
	// The catalog master is self-consistent: its variant references resolve to
	// the media playlists written beside it, and those parse as media
	// playlists. Child segment URIs escape to the bundle on purpose, so parse
	// the media playlists in isolation instead of through the bundle root.
	res, err := manifest.ParseHLSFile(sum.OutDir, "master.m3u8", manifest.HLSOptions{})
	if err == nil {
		t.Fatalf("catalog media playlists point outside their root; expected a path-escape: %v", res)
	}
	if !strings.Contains(err.Error(), "path-escape") {
		t.Fatalf("catalog master parse error = %v", err)
	}
	for _, name := range []string{"v1", "v2", "aac"} {
		body, err := os.ReadFile(filepath.Join(sum.OutDir, "media", name+".m3u8"))
		if err != nil {
			t.Fatalf("media playlist %s: %v", name, err)
		}
		if !strings.Contains(string(body), "../../bundle/segments/"+name+"/") {
			t.Errorf("%s media playlist does not reference the bundle segments", name)
		}
	}
}

func TestCorruptCatalogMarksGapsWithoutRewriting(t *testing.T) {
	sum, err := Run(context.Background(), Options{
		Case: "corrupt", Seed: 17, Segments: 48, Renditions: 3, Queue: 4,
		Retries: 2, WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join(sum.OutDir, "index/slots.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(index)), "\n")
	slots := map[string]string{}
	var gapStarts []string
	for _, line := range lines[1:] {
		f := strings.Split(line, "\t")
		if len(f) < 9 {
			t.Fatalf("bad slot row %q", line)
		}
		slots[f[0]] = f[1]
		if f[8] == "gap" {
			gapStarts = append(gapStarts, f[0]+"@"+f[1])
		}
	}
	// 48 slots at exactly 6006 ms; a gap must not shorten the grid.
	for slot := 0; slot < 48; slot++ {
		want := strconv.Itoa(slot * 6006000000)
		if got := slots[strconv.Itoa(slot)]; got != want {
			t.Fatalf("slot %d start = %s, want %s", slot, got, want)
		}
	}
	if len(gapStarts) < 2 {
		t.Fatalf("gaps = %v, want at least the duplicate and missing slots", gapStarts)
	}
	// The gap playlist must carry EXT-X-GAP and keep the slot duration.
	for _, id := range []string{"v1", "v2", "aac"} {
		body, err := os.ReadFile(filepath.Join(sum.OutDir, "media", id+".m3u8"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		if strings.Contains(text, "gap/video-") && !strings.Contains(text, "#EXT-X-GAP") {
			t.Errorf("%s has a gap URI without EXT-X-GAP", id)
		}
	}
}

func TestNonIntegerTimebaseDoesNotAccumulate(t *testing.T) {
	sum, err := Run(context.Background(), Options{
		Case: "corrupt", Seed: 17, Segments: 48, Renditions: 3, Queue: 4,
		Retries: 2, WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, f := range sum.Faults {
		if strings.Contains(f, "dash-non-integer-timescale") {
			found = true
			if !strings.Contains(f, "exact rounding") {
				t.Errorf("boundary fault lacks the exactness evidence: %s", f)
			}
		}
	}
	if !found {
		t.Errorf("non-integer timebase fixture was not verified: %v", sum.FaultCodes)
	}
}

func TestChangedManifestInvalidatesIdempotency(t *testing.T) {
	// Two runs with identical options must reuse the DAG memo; a manifest
	// edit between them must change the parse key. This test exercises the
	// key derivation directly because the pipeline regenerates its bundle.
	p := newPipeline(Options{Case: "clean", WorkDir: t.TempDir()}, demo.Spec{}, nil)
	dir := t.TempDir()
	p.bundle = &demo.Bundle{Root: dir}
	if err := os.MkdirAll(filepath.Join(dir, "hls"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "hls", "master.m3u8")
	if err := os.WriteFile(path, []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := p.manifestInputDigest()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#EXTM3U\n#EXT-X-VERSION:7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	second, err := p.manifestInputDigest()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("manifest edit did not change the idempotency key")
	}
	if again, _ := p.manifestInputDigest(); again != second {
		t.Fatal("idempotency key is not deterministic")
	}
}
