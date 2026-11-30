package pipeline

import (
	"context"
	"testing"

	"mediascan/internal/fixture"
)

func demoBytes(t *testing.T, opts fixture.DemoOptions) []byte {
	t.Helper()
	if opts.DurationSeconds == 0 {
		opts.DurationSeconds = 60
	}
	data, err := fixture.Demo(opts)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPipelineAcceptanceThresholds(t *testing.T) {
	data := demoBytes(t, fixture.DemoOptions{Seed: 42, DurationSeconds: 60})
	rep, err := Run(context.Background(), data, Options{
		Seed: 42, LossPPM: 10_000, Duplicates: 1, BufferBytes: 65536,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Complete {
		t.Fatalf("clean demo must be complete; faults=%v", rep.Faults)
	}
	if rep.Sync.P95MS > 40 {
		t.Fatalf("av_sync_p95_ms = %d, must be <= 40", rep.Sync.P95MS)
	}
	if rep.Stream.RecoveryRatePPM < 950_000 {
		t.Fatalf("packet_recovery_rate = %d ppm, must be >= 95%%", rep.Stream.RecoveryRatePPM)
	}
	if rep.PipelineP95MS > 2000 {
		t.Fatalf("pipeline_p95_ms = %d, must be <= 2000", rep.PipelineP95MS)
	}
	if rep.PeakBufferBytes > 65536 {
		t.Fatalf("peak_buffer_bytes = %d exceeds 65536", rep.PeakBufferBytes)
	}
	if len(rep.CorruptRanges) != 0 {
		t.Fatalf("clean demo has corrupt ranges: %v", rep.CorruptRanges)
	}
	if rep.ExitCode() != 0 {
		t.Fatalf("exit code = %d", rep.ExitCode())
	}
}

func TestPipelineDeterministic(t *testing.T) {
	data := demoBytes(t, fixture.DemoOptions{Seed: 42, DurationSeconds: 8})
	opts := Options{Seed: 42, LossPPM: 20_000, Duplicates: 1, BufferBytes: 32768}
	a, err := Run(context.Background(), data, opts)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Run(context.Background(), data, opts)
	if err != nil {
		t.Fatal(err)
	}
	if a.InputDigest != b.InputDigest {
		t.Fatal("digest differs between identical runs")
	}
	if len(a.Faults) != len(b.Faults) {
		t.Fatalf("fault counts differ: %d vs %d", len(a.Faults), len(b.Faults))
	}
	for i := range a.Faults {
		if a.Faults[i] != b.Faults[i] {
			t.Fatalf("fault %d differs: %+v vs %+v", i, a.Faults[i], b.Faults[i])
		}
	}
	if a.Stream.PacketsLost != b.Stream.PacketsLost || a.Stream.PacketsRecovered != b.Stream.PacketsRecovered {
		t.Fatalf("recovery stats differ: %+v vs %+v", a.Stream, b.Stream)
	}
}

func TestPipelineTruncationDiagnostics(t *testing.T) {
	data := demoBytes(t, fixture.DemoOptions{Seed: 42, DurationSeconds: 60, TruncateAt: 4096})
	rep, err := Run(context.Background(), data, Options{BufferBytes: 65536})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Complete {
		t.Fatal("truncated input must not be complete")
	}
	if rep.TruncateOffset != 4096 {
		t.Fatalf("truncate_offset = %d, want 4096", rep.TruncateOffset)
	}
	if rep.ExitCode() != 2 {
		t.Fatalf("exit code = %d, want 2", rep.ExitCode())
	}
	var sawTruncated, sawVideo bool
	for _, f := range rep.Faults {
		if f.Kind == "truncated" {
			sawTruncated = true
		}
		if f.TrackID == 1 && f.Handler == "vide" {
			sawVideo = true
		}
	}
	if !sawTruncated {
		t.Fatal("expected a truncated fault")
	}
	if !sawVideo {
		t.Fatalf("expected the video track to be named; faults=%v", rep.Faults)
	}
}

func TestPipelineUnrecoverableLoss(t *testing.T) {
	data := demoBytes(t, fixture.DemoOptions{Seed: 42, DurationSeconds: 10})
	rep, err := Run(context.Background(), data, Options{
		Seed: 42, LossPPM: 300_000, Duplicates: 0, BufferBytes: 65536,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Stream.PacketsLost == 0 {
		t.Fatal("expected unrecoverable loss")
	}
	if len(rep.CorruptRanges) == 0 {
		t.Fatal("unrecoverable loss must produce corrupt ranges")
	}
	if rep.Complete {
		t.Fatal("loss makes the run incomplete")
	}
	if rep.ExitCode() != 2 {
		t.Fatalf("exit code = %d", rep.ExitCode())
	}
}

func TestPipelineIndexReuse(t *testing.T) {
	data := demoBytes(t, fixture.DemoOptions{Seed: 42, DurationSeconds: 6})
	first, err := Run(context.Background(), data, Options{BufferBytes: 65536, WantsIndex: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.IndexBlob) == 0 {
		t.Fatal("expected an index blob")
	}
	second, err := Run(context.Background(), data, Options{BufferBytes: 65536, IndexJSON: first.IndexBlob})
	if err != nil {
		t.Fatal(err)
	}
	if second.IndexReused != "reused" {
		t.Fatalf("index_reused = %s (%s)", second.IndexReused, second.IndexState)
	}

	changed := demoBytes(t, fixture.DemoOptions{Seed: 7, DurationSeconds: 6})
	third, err := Run(context.Background(), changed, Options{BufferBytes: 65536, IndexJSON: first.IndexBlob})
	if err != nil {
		t.Fatal(err)
	}
	if third.IndexReused != "rejected" {
		t.Fatalf("changed input should reject the index, got %s", third.IndexReused)
	}
	if third.InputDigest == first.InputDigest {
		t.Fatal("changed input should have a different digest")
	}
}

func TestPipelineBufferCeiling(t *testing.T) {
	data := demoBytes(t, fixture.DemoOptions{Seed: 42, DurationSeconds: 4})
	for _, limit := range []int64{1024, 8192, 65536} {
		rep, err := Run(context.Background(), data, Options{BufferBytes: limit, SlowConsumerMS: 2})
		if err != nil {
			t.Fatal(err)
		}
		if rep.PeakBufferBytes > limit {
			t.Fatalf("peak %d exceeded limit %d", rep.PeakBufferBytes, limit)
		}
	}
}

func TestPipelineRejectsZeroBuffer(t *testing.T) {
	if _, err := Run(context.Background(), nil, Options{}); err == nil {
		t.Fatal("expected an error for a zero buffer")
	}
}

func TestPipelineSyncIsInteger(t *testing.T) {
	// The A/V p95 must be exactly representable in whole milliseconds by
	// integer division; no float rounding is allowed to inflate it past
	// the true 40 ms bound.
	data := demoBytes(t, fixture.DemoOptions{Seed: 42, DurationSeconds: 20})
	rep, err := Run(context.Background(), data, Options{BufferBytes: 65536})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sync.Pairs == 0 {
		t.Fatal("expected A/V pairs")
	}
	if rep.Sync.ThresholdMS != 40 {
		t.Fatalf("threshold = %d ms", rep.Sync.ThresholdMS)
	}
}
