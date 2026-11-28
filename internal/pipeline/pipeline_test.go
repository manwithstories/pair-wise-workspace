package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"pairflow/internal/clock"
	"pairflow/internal/render"
	"pairflow/internal/subtitle"
	"pairflow/internal/timeline"
)

func makeTimeline(t *testing.T, n int) *timeline.Timeline {
	t.Helper()
	tracks := []timeline.Track{
		{Name: "eng", Priority: 0},
		{Name: "chi", Priority: 1},
	}
	for i := 0; i < n; i++ {
		start := int64(i) * 24000
		end := start + 12000
		tracks[0].Cues = append(tracks[0].Cues, subtitle.Cue{
			Track: "eng", Index: i, Start: start, End: end, Text: "line one",
		})
		if i%3 == 0 {
			tracks[1].Cues = append(tracks[1].Cues, subtitle.Cue{
				Track: "chi", Index: i, Start: start, End: end, Text: "第二行",
			})
		}
	}
	tl, errs := timeline.Compose(tracks, int64(n)*24000, clock.Rate25)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	return tl
}

func streamConfig(t *testing.T, dir string, total int, capBytes int) StreamConfig {
	t.Helper()
	return StreamConfig{
		OutDir:        dir,
		CapBytes:      capBytes,
		TotalFrames:   total,
		FrameTicks:    clock.Rate25.TicksPerFrame,
		TickRate:      clock.TickRate,
		FPS:           "25",
		Rate:          clock.Rate25,
		SourceDigest:  "fixture-digest",
		DurationTicks: int64(total) * clock.Rate25.TicksPerFrame,
		CheckpointDir: filepath.Join(dir, "ckpt"),
	}
}

func TestStreamWritesFramesAndStats(t *testing.T) {
	dir := t.TempDir()
	tl := makeTimeline(t, 20)
	var totalBytes int64
	sink := SinkFunc(func(r Record) error {
		path := FramePath(dir, "frames", r.Index)
		if err := render.WritePNG(path, r.PNG); err != nil {
			return err
		}
		totalBytes += int64(len(r.PNG))
		return nil
	})
	res, err := Run(t.Context(), tl, timeline.DefaultFrameSpec(),
		streamConfig(t, dir, 20, 1<<20), sink)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Complete || res.Interrupted {
		t.Errorf("result = %+v", res)
	}
	if len(res.Frames) != 20 {
		t.Fatalf("frames = %d", len(res.Frames))
	}
	if totalBytes == 0 {
		t.Fatal("no bytes written")
	}
	if res.PeakBuffer > 1<<20 {
		t.Errorf("peak buffer %d exceeded cap", res.PeakBuffer)
	}
	// No checkpoint survives a complete run.
	if Exists(filepath.Join(dir, "ckpt")) {
		t.Error("checkpoint kept after complete run")
	}
	for i, d := range res.Frames {
		if d.Index != i {
			t.Errorf("digest order broken at %d", i)
		}
		if raw, err := os.ReadFile(FramePath(dir, "frames", i)); err != nil {
			t.Errorf("frame %d missing: %v", i, err)
		} else if render.Sum(raw) != d.SHA256 {
			t.Errorf("frame %d hash mismatch", i)
		}
	}
}

func TestStreamInterruptKeepsCheckpointThenResumesEqual(t *testing.T) {
	dir := t.TempDir()
	tl := makeTimeline(t, 30)
	cfg := streamConfig(t, dir, 30, 1<<20)
	cfg.InterruptAfter = 12
	sink := SinkFunc(func(r Record) error {
		return render.WritePNG(FramePath(dir, "frames", r.Index), r.PNG)
	})
	first, err := Run(t.Context(), tl, timeline.DefaultFrameSpec(), cfg, sink)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if !first.Interrupted || first.Complete {
		t.Errorf("first run result = %+v", first)
	}
	if first.Checkpoint == nil || first.Checkpoint.NextFrame < 1 {
		t.Fatalf("no checkpoint or empty prefix: %+v", first.Checkpoint)
	}
	if !Exists(cfg.CheckpointDir) {
		t.Fatal("checkpoint file absent")
	}
	loaded, err := LoadCheckpoint(cfg.CheckpointDir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.NextFrame != first.Checkpoint.NextFrame {
		t.Errorf("persisted prefix = %d, want %d", loaded.NextFrame, first.Checkpoint.NextFrame)
	}

	cfg2 := cfg
	cfg2.InterruptAfter = 0
	cfg2.StartFrame = loaded.NextFrame
	cfg2.Resume = loaded
	second, err := Run(t.Context(), tl, timeline.DefaultFrameSpec(), cfg2, sink)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if !second.Complete {
		t.Errorf("resume incomplete: %+v", second)
	}
	if len(second.Frames) != 30 {
		t.Fatalf("resumed frames = %d", len(second.Frames))
	}
	for i := range first.Frames {
		if first.Frames[i] != second.Frames[i] {
			t.Fatalf("prefix digest %d differs after resume", i)
		}
	}
	full := t.TempDir()
	cfg3 := streamConfig(t, full, 30, 1<<20)
	sink3 := SinkFunc(func(r Record) error {
		return render.WritePNG(FramePath(full, "frames", r.Index), r.PNG)
	})
	third, err := Run(t.Context(), tl, timeline.DefaultFrameSpec(), cfg3, sink3)
	if err != nil {
		t.Fatal(err)
	}
	for i := range second.Frames {
		if second.Frames[i].SHA256 != third.Frames[i].SHA256 {
			t.Fatalf("resume frame %d hash differs from clean run", i)
		}
	}
}
