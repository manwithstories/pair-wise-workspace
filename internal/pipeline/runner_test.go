package pipeline_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asticode/go-astiav"

	"archivectl/internal/fixture"
	"archivectl/internal/manifest"
	"archivectl/internal/model"
	"archivectl/internal/pipeline"
)

// makeFixture writes a short clean archive once for the pipeline tests.
func makeFixture(t *testing.T, dir string) string {
	t.Helper()
	astiav.SetLogLevel(astiav.LogLevelQuiet)
	syn, err := fixture.Generate(fixture.Options{DurationMS: 8000, FPS: 24, VideoWidth: 320, VideoHeight: 180})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	p := filepath.Join(dir, "in.rtpf")
	if _, err := fixture.WriteRTPF(p, syn.Packets, fixture.Options{}); err != nil {
		t.Fatalf("write: %v", err)
	}
	return p
}

func baseConfig(in, out string) pipeline.Config {
	cfg := pipeline.DefaultConfig()
	cfg.InputPath = in
	cfg.OutDir = out
	cfg.SegmentMin = 2 * time.Second
	cfg.SegmentMax = 6 * time.Second
	return cfg
}

func TestRunCompletesAndIsDeterministic(t *testing.T) {
	dir := t.TempDir()
	in := makeFixture(t, dir)
	cfg := baseConfig(in, filepath.Join(dir, "a"))
	res, err := pipeline.Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Segments == 0 || res.Quality.BitrateActual == 0 {
		t.Fatalf("empty result: %+v", res)
	}
	if res.Quality.BitrateDeviationPct > 5 || res.Quality.BitrateDeviationPct < -5 {
		t.Fatalf("bitrate deviation %.2f outside 5%%", res.Quality.BitrateDeviationPct)
	}
	if res.Quality.AlignmentErrorMS > 1 {
		t.Fatalf("alignment error %d ms", res.Quality.AlignmentErrorMS)
	}
	first, err := os.ReadFile(res.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg2 := baseConfig(in, filepath.Join(dir, "b"))
	res2, err := pipeline.Run(context.Background(), cfg2)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	second, _ := os.ReadFile(res2.ManifestPath)
	if string(first) != string(second) {
		t.Fatal("manifest not byte identical across runs")
	}
	if res.PeakMemoryMB > 256 {
		t.Fatalf("peak memory %d MB over budget", res.PeakMemoryMB)
	}
}

func TestPauseThenResumeMatchesFullRun(t *testing.T) {
	dir := t.TempDir()
	in := makeFixture(t, dir)

	fullCfg := baseConfig(in, filepath.Join(dir, "full"))
	full, err := pipeline.Run(context.Background(), fullCfg)
	if err != nil {
		t.Fatalf("full run: %v", err)
	}
	fullBytes, _ := os.ReadFile(full.ManifestPath)

	resumeCfg := baseConfig(in, filepath.Join(dir, "resume"))
	resumeCfg.StopAfter = 1
	if _, err := pipeline.Run(context.Background(), resumeCfg); err != model.ErrPaused {
		t.Fatalf("expected pause, got %v", err)
	}
	committedBefore := countSegments(t, resumeCfg.OutDir)
	r2 := baseConfig(in, filepath.Join(dir, "resume"))
	r2.Resume = true
	res, err := pipeline.Run(context.Background(), r2)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	resumedBytes, _ := os.ReadFile(res.ManifestPath)
	if string(fullBytes) != string(resumedBytes) {
		t.Fatal("resumed manifest differs from the full run")
	}
	if countSegments(t, resumeCfg.OutDir) < committedBefore {
		t.Fatal("resume removed committed segments")
	}
}

func TestResumeWithoutCheckpointFails(t *testing.T) {
	dir := t.TempDir()
	in := makeFixture(t, dir)
	cfg := baseConfig(in, filepath.Join(dir, "empty"))
	cfg.Resume = true
	_, err := pipeline.Run(context.Background(), cfg)
	if !model.IsUnrecoverable(err) {
		t.Fatalf("expected unrecoverable, got %v", err)
	}
	if model.ExitCode(err) != model.ExitUnrecoverable {
		t.Fatalf("exit code = %d", model.ExitCode(err))
	}
}

func TestQueueBoundsRejected(t *testing.T) {
	cfg := pipeline.DefaultConfig()
	cfg.Queue = 65
	if err := cfg.Validate(); err == nil {
		t.Fatal("queue 65 must be rejected")
	}
	cfg.Queue = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("queue 0 must be rejected")
	}
}

func TestCancellationStopsRun(t *testing.T) {
	dir := t.TempDir()
	in := makeFixture(t, dir)
	cfg := baseConfig(in, filepath.Join(dir, "cancel"))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	res, err := pipeline.Run(ctx, cfg)
	if err == nil {
		t.Fatalf("cancelled run reported success: %+v", res)
	}
}

func countSegments(t *testing.T, dir string) int {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if filepath.Ext(e.Name()) == ".mkv" {
			n++
		}
	}
	return n
}

var _ = manifest.FileName

func TestDamagedRunReportsFaultsAndTruncation(t *testing.T) {
	dir := t.TempDir()
	astiav.SetLogLevel(astiav.LogLevelQuiet)
	opts := fixture.Options{
		DurationMS:     12000,
		FPS:            24,
		VideoWidth:     320,
		VideoHeight:    180,
		DropEvery:      17,
		ReorderRun:     9,
		DuplicateEvery: 5,
		TruncateTail:   3,
	}
	syn, err := fixture.Generate(opts)
	if err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(dir, "damaged.rtpf")
	if _, err := fixture.WriteRTPF(in, syn.Packets, opts); err != nil {
		t.Fatal(err)
	}
	cfg := baseConfig(in, filepath.Join(dir, "out"))
	res, err := pipeline.Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	want := map[model.FaultClass]bool{
		model.ClassDroppedPacket:   true,
		model.ClassDuplicatePacket: true,
		model.ClassLatePacket:      true,
		model.ClassTruncatedTail:   true,
	}
	for class := range want {
		if res.Faults.Counts[string(class)] == 0 {
			t.Fatalf("missing fault %s in %v", class, res.Faults.Counts)
		}
	}
	if res.Segments == 0 {
		t.Fatal("no recoverable segments produced")
	}
	if res.Counters.Truncated == 0 {
		t.Fatal("truncated tail not counted")
	}
}

func TestUnwritableOutputIsUnrecoverable(t *testing.T) {
	dir := t.TempDir()
	in := makeFixture(t, dir)
	out := filepath.Join(dir, "ro")
	if err := os.MkdirAll(out, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(out, 0o755)
	cfg := baseConfig(in, filepath.Join(out, "nested"))
	_, err := pipeline.Run(context.Background(), cfg)
	if !model.IsUnrecoverable(err) {
		t.Fatalf("expected unrecoverable, got %v", err)
	}
	if model.ExitCode(err) != model.ExitUnrecoverable {
		t.Fatalf("exit = %d", model.ExitCode(err))
	}
}
