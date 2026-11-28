package main

import (
	"context"
	"fmt"
	"image"
	"io"
	"sync"
	"time"

	"archivecheck/internal/adapter/sequence"
	"archivecheck/internal/archive"
	"archivecheck/internal/media"
	"archivecheck/internal/stream"
	"archivecheck/internal/timeline"
)

// runner owns one demo execution: source tree, plan, writer and metrics.
type runner struct {
	cfg        demoConfig
	out        io.Writer
	plan       timeline.Plan
	srcRoot    string
	writer     *archive.Writer
	mu         sync.Mutex
	notes      []archive.QuarantineNote
	seen       map[string]bool
	persistErr error
}

// newRunner binds a runner to the source tree produced by the initial run.
func newRunner(cfg demoConfig, out io.Writer, plan timeline.Plan, srcRoot string) *runner {
	return &runner{cfg: cfg, out: out, plan: plan, srcRoot: srcRoot, seen: map[string]bool{}}
}

// sampleTime returns the global time of sample index i.
func (r *runner) sampleTime(i int) int64 {
	return r.plan.StartNs + int64(i)*r.plan.SampleNs
}

// composeAt renders one sample, isolating recoverable per-layer faults. A
// failed layer is recorded and left out; the remaining tracks still compose,
// so the output sample exists but the failure is never hidden.
func (r *runner) composeAt(t int64) (image.Image, []string, error) {
	out := image.NewRGBA(image.Rect(0, 0, r.plan.Width, r.plan.Height))
	var layers []string
	for _, tr := range r.plan.Tracks {
		clip := r.plan.ClipAt(tr, t)
		if clip == nil {
			continue
		}
		ref, err := timeline.FrameAt(*clip, r.plan.Timebase, t)
		if err != nil {
			return nil, nil, err
		}
		src, err := sequence.LoadFrame(r.srcRoot, ref)
		if err != nil {
			if f, ok := media.AsFault(err); ok && f.Recoverable {
				r.quarantine(f, ref)
				continue
			}
			return nil, nil, err
		}
		// Every track shares the composition dimensions. If a loader ever
		// returns a different size it is a corrupt source, not something to
		// silently crop or rescale: the archive must store exact pixels.
		if b := src.Bounds(); b.Dx() != r.plan.Width || b.Dy() != r.plan.Height {
			return nil, nil, media.NewFault(media.FaultDimensionMismatch, media.StageTimeline,
				"track %s frame %d is %dx%d, composition is %dx%d",
				tr.Name, ref.Sequence, b.Dx(), b.Dy(), r.plan.Width, r.plan.Height).
				WithTrack(tr.Name).WithFrame(ref.Sequence)
		}
		timeline.DrawLayer(out, src, clip.Opacity)
		layers = append(layers, tr.Name)
	}
	if len(layers) == 0 {
		return nil, nil, media.NewFault(media.FaultInvalidManifest, media.StageTimeline,
			"sample %dns has no usable track", t).WithSpan(t, t)
	}
	return out, layers, nil
}

func (r *runner) quarantine(f *media.Fault, ref media.FrameRef) {
	key := fmt.Sprintf("%s/%d/%s", ref.Track, ref.Sequence, f.Code)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen[key] {
		return
	}
	if r.seen == nil {
		r.seen = map[string]bool{}
	}
	r.seen[key] = true
	note := archive.QuarantineNote{
		Track: ref.Track, Frame: ref.Sequence, Code: string(f.Code),
		Source: ref.Source, Detail: f.Detail, TimeNs: ref.TimestampNs,
	}
	seq := len(r.notes)
	r.notes = append(r.notes, note)
	if r.writer != nil {
		// Persist immediately so a canceled run still leaves its evidence.
		r.persistErr = r.writer.AppendQuarantine(note, seq)
	}
}

// commitRange composes and archives all total frames. The first skipFrames
// already exist in the bundle from an earlier run and are skipped without
// recomposition. Quarantined frames are recorded as notes and left as gaps.
func (r *runner) commitRange(ctx context.Context, w *archive.Writer, specs []archive.SegmentSpec,
	skipFrames int, total int, slow time.Duration) (stream.Stats, error) {
	r.writer = w
	defer func() { r.writer = nil }()

	budget, err := stream.NewBudget(r.cfg.BudgetBytes)
	if err != nil {
		return stream.Stats{}, err
	}
	pipe := &stream.Pipeline{Queue: r.cfg.Queue, Budget: budget, MaxFrameBytes: 4 << 20}

	generator := func(ctx context.Context, i int) (stream.Frame, error) {
		if i < skipFrames {
			return stream.Frame{Skip: true}, nil
		}
		t := r.sampleTime(i)
		img, _, err := r.composeAt(t)
		if err != nil {
			return stream.Frame{}, err
		}
		data, sum, err := media.EncodePNG(img)
		if err != nil {
			return stream.Frame{}, err
		}
		return stream.Frame{Data: data, SHA256: sum, TimeNs: t, Cost: int64(len(data))}, nil
	}

	var segPtr int
	// Start the segment pointer at the first segment not skipped.
	for segPtr < len(specs) && specs[segPtr].LastIndex < skipFrames {
		segPtr++
	}
	var buf [][]byte
	var writeErr error

	consumer := func(ctx context.Context, f stream.Frame) error {
		if slow > 0 {
			waitCtx(ctx, slow)
		}
		if f.Skip {
			return nil
		}
		if writeErr != nil {
			return writeErr
		}
		for segPtr < len(specs) && f.Index > specs[segPtr].LastIndex {
			segPtr++
		}
		if segPtr >= len(specs) {
			writeErr = media.NewFault(media.FaultIndexOutOfRange, media.StageArchive,
				"frame %d has no planned segment", f.Index).WithFrame(f.Index)
			return writeErr
		}
		spec := specs[segPtr]
		buf = append(buf, f.Data)
		if len(buf) == spec.Frames {
			if _, err := w.WriteSegment(spec, buf); err != nil {
				writeErr = err
				return err
			}
			if err := w.Flush(); err != nil {
				writeErr = err
				return err
			}
			buf = nil
			segPtr++
		}
		return nil
	}

	stats, runErr := pipe.Run(ctx, total, generator, consumer)
	if r.persistErr != nil {
		return stats, r.persistErr
	}
	if writeErr != nil {
		return stats, writeErr
	}
	if runErr != nil {
		if f, ok := media.AsFault(runErr); ok && f.Code == media.FaultCanceled {
			// A deliberate pause: persist the index and report cleanly.
			if err := w.Flush(); err != nil {
				return stats, err
			}
			return stats, nil
		}
		return stats, runErr
	}
	if len(buf) != 0 {
		return stats, media.NewFault(media.FaultInvalidManifest, media.StageArchive,
			"run ended with %d uncommitted frames", len(buf))
	}
	return stats, w.Flush()
}

// waitCtx sleeps for d or until ctx is done, whichever comes first.
func waitCtx(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
