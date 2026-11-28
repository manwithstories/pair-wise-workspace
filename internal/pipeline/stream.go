package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/render"
	"pairflow/internal/timeline"
)

// Sink consumes delivered records. The demo writes PNGs and folds stats.
type Sink interface {
	Consume(Record) error
}

// SinkFunc adapts a function to Sink.
type SinkFunc func(Record) error

// Consume implements Sink.
func (f SinkFunc) Consume(r Record) error { return f(r) }

// StreamConfig describes one bounded pipeline run.
type StreamConfig struct {
	// OutDir is where PNG frames are written.
	OutDir string
	// FramesDir is the frame subdirectory, "frames" by default.
	FramesDir string
	// CapBytes bounds queued PNG payload.
	CapBytes int
	// ConsumerDelay models a slow disk.
	ConsumerDelayMs int
	// InterruptAfter stops the producer after this many frames (0 = never).
	// A negative value is also treated as never.
	InterruptAfter int
	// StartFrame resumes at this ordinal; earlier digests must already be
	// in the checkpoint carried by Resume.
	StartFrame int
	// TotalFrames is the number of output frames in the timeline.
	TotalFrames int
	// TickRate is the shared timeline resolution, recorded in checkpoints.
	TickRate int64
	// FPS is the exact rate label, recorded in checkpoints.
	FPS string
	// Rate is the frame rate the timeline is delivered at.
	Rate clock.FrameRate
	// SourceDigest identifies the composed sources.
	SourceDigest string
	// DurationTicks is the timeline extent.
	DurationTicks int64
	// FrameTicks is one frame at the configured rate.
	FrameTicks int64
	// Chunk is the checkpoint flush cadence: a snapshot is written every
	// Chunk consumed frames so a killed process leaves a usable prefix.
	Chunk int
	// CheckpointDir is where resumable state is written.
	CheckpointDir string
	// Resume carries previously consumed digests.
	Resume *Checkpoint
}

// Result reports the outcome of a streamed run.
type Result struct {
	Frames       []FrameDigest
	Complete     bool
	Interrupted  bool
	Checkpoint   *Checkpoint
	PeakBuffer   int
	BytesWritten int64
	FirstError   error
}

// Run streams frames from a timeline to the sink. Frames are rendered as
// the producer advances; only one Record is materialized at a time per
// side, so memory is bounded by CapBytes plus a single frame. The consumer
// closes over the queue; on cancel the producer closes the queue after the
// consumer drains, and the checkpoint captures the consumed prefix.
func Run(ctx context.Context, tl *timeline.Timeline, spec timeline.FrameSpec, cfg StreamConfig, sink Sink) (Result, error) {
	if cfg.FramesDir == "" {
		cfg.FramesDir = "frames"
	}
	if cfg.CapBytes < 1 {
		cfg.CapBytes = 1 << 20
	}
	if err := os.MkdirAll(filepath.Join(cfg.OutDir, cfg.FramesDir), 0o755); err != nil {
		return Result{}, fault.New(fault.StageRender, "E_OUT_DIR", cfg.OutDir, 0, "",
			"cannot create frames directory: %v", err)
	}

	q := NewQueue(cfg.CapBytes)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var consumed []FrameDigest
	var consumedMu sync.Mutex
	var firstError error

	consumeErrOnce := func(err error) {
		if err == nil {
			return
		}
		if firstError == nil {
			firstError = err
		}
		cancel()
	}

	consumerDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		for {
			rec, ok := q.Pop()
			if !ok {
				return
			}
			SleepConsumer(delayOf(cfg.ConsumerDelayMs))
			if err := sink.Consume(rec); err != nil {
				consumeErrOnce(err)
				continue
			}
			if err := verifySaved(filepath.Join(cfg.OutDir, cfg.FramesDir, frameName(rec.Index)), rec); err != nil {
				consumeErrOnce(err)
				continue
			}
			consumedMu.Lock()
			consumed = append(consumed, rec.Digest())
			flush := cfg.Chunk > 0 && len(consumed)%cfg.Chunk == 0
			consumedMu.Unlock()
			if flush && cfg.CheckpointDir != "" {
				if err := SaveCheckpoint(cfg.CheckpointDir, snapshot(cfg, consumed, q.PeakBytes(), false)); err != nil {
					consumeErrOnce(err)
				}
			}
		}
	}()

	// The diff baseline is the empty canvas, so per-frame changed pixels
	// do not depend on where a run starts.
	baseline := render.Canvas(spec)
	produced := 0
	interrupted := false
	startFrame := cfg.StartFrame
	if startFrame < 0 {
		startFrame = 0
	}
	for idx := startFrame; idx < cfg.TotalFrames; idx++ {
		if cfg.InterruptAfter > 0 && produced >= cfg.InterruptAfter {
			interrupted = true
			cancel()
			break
		}
		select {
		case <-runCtx.Done():
			interrupted = true
		default:
		}
		if interrupted {
			break
		}
		pts := int64(idx) * cfg.FrameTicks
		opts := render.Options{Rate: cfg.Rate, Spec: spec, Source: cfg.SourceDigest, Index: idx}
		f, err := render.RenderFrame(tl, pts, opts)
		if err != nil {
			consumeErrOnce(fault.New(fault.StageRender, "E_RENDER", cfg.SourceDigest, pts, "",
				"frame %d: %v", idx, err))
			break
		}
		data, err := render.EncodePNG(f.Image)
		if err != nil {
			consumeErrOnce(err)
			break
		}
		f.ChangedPixels = render.ChangedPixels(baseline, f.Image)
		rec := ToRecord(f, data)
		if !q.Push(runCtx, rec) {
			interrupted = true
			break
		}
		produced++
	}
	q.Cancel()
	q.CloseProducer()
	<-consumerDone

	consumedMu.Lock()
	fresh := append([]FrameDigest(nil), consumed...)
	consumedMu.Unlock()

	if firstError != nil {
		return Result{Frames: fresh, PeakBuffer: q.PeakBytes(), FirstError: firstError}, firstError
	}

	// A resumable run starts from the persisted prefix. The prefix frames
	// are not regenerated, so they are carried verbatim and checked against
	// the checkpoint's own recorded identity rather than this run's output.
	var prefix []FrameDigest
	if cfg.Resume != nil {
		if cfg.StartFrame != cfg.Resume.NextFrame {
			return Result{}, fault.New(fault.StageCheckpoint, "E_CKPT_PREFIX", cfg.SourceDigest,
				cfg.Resume.NextPTS, "", "start frame %d does not match checkpoint next %d",
				cfg.StartFrame, cfg.Resume.NextFrame)
		}
		if cfg.Resume.SourceDigest != cfg.SourceDigest {
			return Result{}, fault.New(fault.StageCheckpoint, "E_CKPT_SOURCE", cfg.SourceDigest,
				0, "", "checkpoint belongs to source %q, not %q",
				cfg.Resume.SourceDigest, cfg.SourceDigest)
		}
		prefix = append([]FrameDigest(nil), cfg.Resume.Frames...)
	}
	digests := append(prefix, fresh...)

	ckpt := snapshot(cfg, digests, q.PeakBytes(), interrupted)
	result := Result{
		Frames:      digests,
		Complete:    !interrupted && len(digests) == cfg.TotalFrames,
		Interrupted: interrupted,
		PeakBuffer:  q.PeakBytes(),
	}
	if !result.Complete {
		if err := SaveCheckpoint(cfg.CheckpointDir, ckpt); err != nil {
			return result, err
		}
		result.Checkpoint = ckpt
	} else {
		_ = Remove(cfg.CheckpointDir)
	}
	return result, nil
}

// snapshot builds a checkpoint from the consumed prefix. It is the single
// constructor for both mid-run flushes and the terminal save, so the on-disk
// shape never depends on which path wrote it.
func snapshot(cfg StreamConfig, digests []FrameDigest, peak int, interrupted bool) *Checkpoint {
	n := len(digests)
	return &Checkpoint{
		Version:      CheckpointVersion,
		TickRate:     cfg.TickRate,
		FPS:          cfg.FPS,
		SourceDigest: cfg.SourceDigest,
		TimelineLen:  cfg.DurationTicks,
		TotalFrames:  cfg.TotalFrames,
		NextFrame:    n,
		NextPTS:      int64(n) * cfg.FrameTicks,
		Frames:       append([]FrameDigest(nil), digests...),
		PeakBuffer:   peak,
		Interrupted:  interrupted,
	}
}

func verifySaved(path string, rec Record) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fault.New(fault.StageRender, "E_FRAME_READ", path, rec.PTS, "",
			"read back frame: %v", err)
	}
	if len(raw) != len(rec.PNG) {
		return fault.New(fault.StageRender, "E_FRAME_SHORT", path, rec.PTS, "",
			"frame on disk is %d bytes, expected %d", len(raw), len(rec.PNG))
	}
	if render.Sum(raw) != rec.SHA256 {
		return fault.New(fault.StageRender, "E_FRAME_HASH", path, rec.PTS, "",
			"frame on disk does not match produced digest")
	}
	return nil
}

func frameName(index int) string {
	return fmt.Sprintf("frame-%04d.png", index)
}

// FramePath is the canonical delivery path for a frame ordinal.
func FramePath(outDir, framesDir string, index int) string {
	return filepath.Join(outDir, framesDir, frameName(index))
}

func delayOf(ms int) time.Duration {
	if ms <= 0 {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}

// IsInterrupted reports whether a result stopped by design.
func IsInterrupted(err error) bool {
	return errors.Is(err, ErrCanceled)
}
