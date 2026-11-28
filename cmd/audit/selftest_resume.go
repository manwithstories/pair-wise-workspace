package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"pairflow/internal/clock"
	"pairflow/internal/pipeline"
	"pairflow/internal/render"
	"pairflow/internal/timeline"
)

// resumeCase interrupts a delivery after a prefix, resumes from the
// checkpoint and proves the resumed frame hashes equal a clean run.
func resumeCase(work string, rate clock.FrameRate) Case {
	dir := filepath.Join(work, "resume")
	tl := selftestTimeline(dir)
	spec := timeline.FrameSpec{Width: 64, Height: 36, LineHeight: 8, GlyphWidth: 4, Margin: 2}
	framesDir := "frames"
	if err := os.MkdirAll(filepath.Join(dir, framesDir), 0o755); err != nil {
		return Case{Name: "resume", Detail: err.Error()}
	}
	cfg := pipeline.StreamConfig{
		OutDir: dir, FramesDir: framesDir, CapBytes: 1 << 16,
		TotalFrames: 6, FrameTicks: rate.TicksPerFrame, Rate: rate,
		FPS: rate.String(), SourceDigest: "selftest", DurationTicks: 6 * rate.TicksPerFrame,
		CheckpointDir: filepath.Join(dir, "ckpt"), InterruptAfter: 2,
	}
	sink := pipeline.SinkFunc(func(r pipeline.Record) error {
		return render.WritePNG(pipeline.FramePath(dir, framesDir, r.Index), r.PNG)
	})
	first, ferr := pipeline.Run(context.Background(), tl, spec, cfg, sink)
	if ferr != nil {
		return Case{Name: "resume", Detail: ferr.Error()}
	}
	if !first.Interrupted || first.Checkpoint == nil {
		return Case{Name: "resume", Detail: "run did not stop with a checkpoint"}
	}
	loaded, lerr := pipeline.LoadCheckpoint(cfg.CheckpointDir)
	if lerr != nil {
		return Case{Name: "resume", Detail: "checkpoint did not reload: " + lerr.Error()}
	}
	cfg2 := cfg
	cfg2.InterruptAfter = 0
	cfg2.StartFrame = loaded.NextFrame
	cfg2.Resume = loaded
	second, serr := pipeline.Run(context.Background(), tl, spec, cfg2, sink)
	if serr != nil {
		return Case{Name: "resume", Detail: serr.Error()}
	}
	clean := filepath.Join(work, "resume-clean")
	if err := os.MkdirAll(filepath.Join(clean, framesDir), 0o755); err != nil {
		return Case{Name: "resume", Detail: err.Error()}
	}
	cleanSink := pipeline.SinkFunc(func(r pipeline.Record) error {
		return render.WritePNG(pipeline.FramePath(clean, framesDir, r.Index), r.PNG)
	})
	c2 := cfg
	c2.OutDir = clean
	c2.InterruptAfter = 0
	c2.CheckpointDir = filepath.Join(clean, "ckpt")
	third, terr := pipeline.Run(context.Background(), tl, spec, c2, cleanSink)
	if terr != nil {
		return Case{Name: "resume", Detail: terr.Error()}
	}
	if len(second.Frames) != len(third.Frames) {
		return Case{Name: "resume", Detail: "frame count differs after resume"}
	}
	for i := range second.Frames {
		if second.Frames[i].SHA256 != third.Frames[i].SHA256 {
			return Case{Name: "resume", Stage: "resume", Offset: second.Frames[i].PTS,
				Detail: fmt.Sprintf("frame %d hash mismatch", i)}
		}
	}
	return Case{Name: "resume", Stage: "resume", Offset: loaded.NextPTS,
		Rejected: true, Recovered: true,
		Detail: fmt.Sprintf("resumed at frame %d, hashes equal", loaded.NextFrame)}
}
