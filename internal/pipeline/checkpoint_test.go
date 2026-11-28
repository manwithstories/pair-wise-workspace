package pipeline

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"pairflow/internal/clock"
	"pairflow/internal/render"
	"pairflow/internal/timeline"
)

func TestTruncatedCheckpointIsIsolated(t *testing.T) {
	dir := t.TempDir()
	tl := makeTimeline(t, 10)
	cfg := streamConfig(t, dir, 10, 1<<20)
	cfg.InterruptAfter = 3
	sink := SinkFunc(func(r Record) error {
		return render.WritePNG(FramePath(dir, "frames", r.Index), r.PNG)
	})
	if _, err := Run(t.Context(), tl, timeline.DefaultFrameSpec(), cfg, sink); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cfg.CheckpointDir, "checkpoint.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Truncate mid-object.
	if err := os.WriteFile(path, raw[:len(raw)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = LoadCheckpoint(cfg.CheckpointDir)
	if err == nil {
		t.Fatal("truncated checkpoint loaded")
	}
	if !errors.Is(err, ErrCheckpointCorrupt) {
		t.Errorf("error = %v, want ErrCheckpointCorrupt", err)
	}
	qpath, err := Quarantine(cfg.CheckpointDir)
	if err != nil {
		t.Fatal(err)
	}
	if qpath == "" {
		t.Fatal("quarantine returned an empty path")
	}
	if _, err := os.Stat(qpath); err != nil {
		t.Fatalf("quarantined file missing at %q: %v", qpath, err)
	}
	if _, statErr := os.Stat(path); statErr == nil {
		t.Error("original checkpoint still present after quarantine")
	}
	// Rebuild from scratch must succeed.
	cfg2 := streamConfig(t, dir, 10, 1<<20)
	cfg2.StartFrame = 0
	res, err := Run(t.Context(), tl, timeline.DefaultFrameSpec(), cfg2, sink)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if !res.Complete || len(res.Frames) != 10 {
		t.Errorf("rebuild result = %+v", res)
	}
}

func TestCheckpointChecksumRejectsBitFlip(t *testing.T) {
	dir := t.TempDir()
	ckpt := &Checkpoint{
		Version: CheckpointVersion, TickRate: clock.TickRate, FPS: "25",
		SourceDigest: "abc", TimelineLen: 1000, TotalFrames: 4, NextFrame: 2,
		NextPTS: 500, Frames: []FrameDigest{
			{Index: 0, PTS: 0, SHA256: "00"},
			{Index: 1, PTS: 250, SHA256: "01"},
		},
	}
	if err := SaveCheckpoint(dir, ckpt); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "checkpoint.json")
	raw, _ := os.ReadFile(path)
	raw = bytes.Replace(raw, []byte(`"sha256": "01"`), []byte(`"sha256": "ff"`), 1)
	os.WriteFile(path, raw, 0o644)
	_, err := LoadCheckpoint(dir)
	if !errors.Is(err, ErrCheckpointCorrupt) {
		t.Errorf("bit-flipped checkpoint = %v, want corrupt", err)
	}
}

func TestContextCancelLeavesUsableCheckpoint(t *testing.T) {
	dir := t.TempDir()
	tl := makeTimeline(t, 40)
	cfg := streamConfig(t, dir, 40, 1<<20)
	cfg.Chunk = 5
	ctx, cancel := context.WithCancel(context.Background())
	var seen int
	sink := SinkFunc(func(r Record) error {
		seen++
		if seen == 12 {
			cancel() // simulate the operator killing the process mid-run
		}
		return render.WritePNG(FramePath(dir, "frames", r.Index), r.PNG)
	})
	res, err := Run(ctx, tl, timeline.DefaultFrameSpec(), cfg, sink)
	if err != nil {
		t.Fatalf("canceled run returned error: %v", err)
	}
	if !res.Interrupted {
		t.Fatalf("cancellation not reported as interrupted: %+v", res)
	}
	if !Exists(cfg.CheckpointDir) {
		t.Fatal("no checkpoint after cancellation")
	}
	ckpt, lerr := LoadCheckpoint(cfg.CheckpointDir)
	if lerr != nil {
		t.Fatalf("checkpoint unusable after cancel: %v", lerr)
	}
	// The checkpoint is whatever prefix was committed when the cancel
	// propagated: non-empty, and short of the full timeline.
	if ckpt.NextFrame < 1 || ckpt.NextFrame >= 40 {
		t.Errorf("checkpoint prefix = %d, want a partial prefix", ckpt.NextFrame)
	}
	cfg2 := cfg
	cfg2.StartFrame = ckpt.NextFrame
	cfg2.Resume = ckpt
	cfg2.CheckpointDir = cfg.CheckpointDir
	resumed, rerr := Run(context.Background(), tl, timeline.DefaultFrameSpec(), cfg2,
		SinkFunc(func(r Record) error { return render.WritePNG(FramePath(dir, "frames", r.Index), r.PNG) }))
	if rerr != nil {
		t.Fatalf("resume after cancel: %v", rerr)
	}
	if !resumed.Complete {
		t.Fatalf("resume incomplete: %+v", resumed)
	}
	clean := t.TempDir()
	ref, _ := Run(context.Background(), tl, timeline.DefaultFrameSpec(),
		streamConfig(t, clean, 40, 1<<20),
		SinkFunc(func(r Record) error { return render.WritePNG(FramePath(clean, "frames", r.Index), r.PNG) }))
	for i := range resumed.Frames {
		if resumed.Frames[i].SHA256 != ref.Frames[i].SHA256 {
			t.Fatalf("frame %d differs from a clean run after resume", i)
		}
	}
}
