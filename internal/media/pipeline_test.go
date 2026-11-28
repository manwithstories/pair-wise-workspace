package media

import (
	"context"
	"errors"
	"testing"
	"time"
)

func buildFixtureBytes(t *testing.T, name string, seed int64) []byte {
	t.Helper()
	data, err := GenerateFixture(FixtureSpec{
		Name: name, Format: "mp4", Width: 64, Height: 48,
		FPS: 25, Frames: 24, Seed: seed,
		Color: &ColorDesc{Primaries: "bt709", Transfer: "bt709", Space: "bt709", Range: "mpeg"},
	})
	if err != nil {
		t.Fatalf("generate %s: %v", name, err)
	}
	return data
}

func TestPipelineDeterministicManifestHash(t *testing.T) {
	data := buildFixtureBytes(t, "studio.mp4", 17)
	run := func(dir string) string {
		p, err := NewPipeline(PipelineConfig{WorkDir: dir,
			Segment: SegmentConfig{CutIntervalUs: 500_000}})
		if err != nil {
			t.Fatal(err)
		}
		_, m, err := p.Run(context.Background(), []SourceInput{{Path: "studio.mp4", Data: data}})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		return m.OutputSHA
	}
	first := run(t.TempDir())
	second := run(t.TempDir())
	if len(first) != 64 || first != second {
		t.Fatalf("manifest hash not stable: %q vs %q", first, second)
	}
}

func TestPipelineInterruptAndResume(t *testing.T) {
	data := buildFixtureBytes(t, "clip.mp4", 7)
	inputs := []SourceInput{{Path: "clip.mp4", Data: data}}
	dir := t.TempDir()

	// First run: stop after committing a few segments.
	p1, err := NewPipeline(PipelineConfig{WorkDir: dir, InterruptAfter: 2,
		Segment: SegmentConfig{CutIntervalUs: 300_000}})
	if err != nil {
		t.Fatal(err)
	}
	_, m1, err := p1.Run(context.Background(), inputs)
	if !errors.Is(err, ErrInterrupt) {
		t.Fatalf("want ErrInterrupt, got %v", err)
	}
	if m1.Committed != 2 {
		t.Fatalf("committed before interrupt = %d, want 2", m1.Committed)
	}

	// Resume on the same work dir without an interrupt.
	p2, err := NewPipeline(PipelineConfig{WorkDir: dir,
		Segment: SegmentConfig{CutIntervalUs: 300_000}})
	if err != nil {
		t.Fatal(err)
	}
	manifest, m2, err := p2.Run(context.Background(), inputs)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if m2.ResumeMs > 1500 {
		t.Fatalf("resume_ms = %d, want <= 1500", m2.ResumeMs)
	}
	// Every planned segment is present exactly once — no duplicate writes.
	ids := map[string]int{}
	for _, s := range manifest.Segments {
		ids[s.SegmentID]++
	}
	for id, n := range ids {
		if n != 1 {
			t.Fatalf("segment %s written %d times", id, n)
		}
	}
	if len(manifest.Segments) <= m1.Committed {
		t.Fatal("resume did not process the remaining segments")
	}
}

func TestPipelineCorruptSourceOffset(t *testing.T) {
	good := buildFixtureBytes(t, "good.mp4", 1)
	corrupt := buildFixtureBytes(t, "bad.mp4", 2)
	cut := len(corrupt) * 2 / 3
	corrupt = corrupt[:cut]
	dir := t.TempDir()
	p, err := NewPipeline(PipelineConfig{WorkDir: dir,
		Segment: SegmentConfig{CutIntervalUs: 500_000}})
	if err != nil {
		t.Fatal(err)
	}
	manifest, m, err := p.Run(context.Background(), []SourceInput{
		{Path: "bad.mp4", Data: corrupt},
		{Path: "good.mp4", Data: good},
	})
	if err != nil {
		t.Fatalf("corrupt source should be skipped, not fatal: %v", err)
	}
	if m.SkippedCorrupt != 1 {
		t.Fatalf("skipped = %d, want 1", m.SkippedCorrupt)
	}
	if m.BadOffsetDelta > 1 {
		t.Fatalf("bad_offset_delta = %d, want <= 1", m.BadOffsetDelta)
	}
	// Committed work from the healthy source is preserved.
	if len(manifest.Segments) == 0 {
		t.Fatal("no segments committed from healthy source")
	}
}

func TestPipelineSlowConsumerBackpressure(t *testing.T) {
	data := buildFixtureBytes(t, "slow.mp4", 5)
	dir := t.TempDir()
	// A deliberately small byte cap forces backpressure with a slow consumer.
	p, err := NewPipeline(PipelineConfig{
		WorkDir:      dir,
		QueueLimit:   4096,
		SlowConsumer: 20 * time.Millisecond,
		Segment:      SegmentConfig{CutIntervalUs: 200_000},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, m, err := p.Run(context.Background(), []SourceInput{{Path: "slow.mp4", Data: data}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if m.PeakQueueBytes > 4096 {
		t.Fatalf("peak queue %d exceeded cap 4096", m.PeakQueueBytes)
	}
	if m.PeakQueueBytes == 0 {
		t.Fatal("peak queue accounting never recorded")
	}
}

func TestPipelineDuplicateDetection(t *testing.T) {
	// Two distinct paths carrying byte-identical content are duplicates.
	data := buildFixtureBytes(t, "orig.mp4", 9)
	dir := t.TempDir()
	p, err := NewPipeline(PipelineConfig{WorkDir: dir,
		Segment: SegmentConfig{CutIntervalUs: 500_000}})
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, err := p.Run(context.Background(), []SourceInput{
		{Path: "copy-a.mp4", Data: data},
		{Path: "copy-b.mp4", Data: data},
	})
	if err != nil {
		t.Fatal(err)
	}
	dups := 0
	for _, s := range manifest.Segments {
		if s.DuplicateOf != "" {
			dups++
		}
	}
	if dups == 0 {
		t.Fatal("identical content was not flagged as duplicate")
	}
}

func TestPipelineContextCancelBounded(t *testing.T) {
	data := buildFixtureBytes(t, "cancel.mp4", 11)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	p, err := NewPipeline(PipelineConfig{WorkDir: dir,
		SlowConsumer: 100 * time.Millisecond,
		Segment:      SegmentConfig{CutIntervalUs: 200_000}})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, _, err = p.Run(ctx, []SourceInput{{Path: "cancel.mp4", Data: data}})
	if time.Since(start) > time.Second {
		t.Fatal("pipeline did not stop within bounded time after cancel")
	}
	_ = err
}
