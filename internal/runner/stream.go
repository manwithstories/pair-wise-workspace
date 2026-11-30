package runner

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"

	"pairflow/internal/index"
	"pairflow/internal/model"
)
// propagateBoundaries marks the immediate neighbours of a directly damaged
// segment with inferred issues. The original direct evidence is never mutated;
// the propagated record carries ConfidenceInferred so consumers can tell the
// boundary from the real corruption edge.
func propagateBoundaries(idx *index.Index) {
	damaged := map[int]bool{}
	for i, seg := range idx.Segments {
		for _, is := range seg.Issues {
			if is.Confidence == model.ConfidenceDirect {
				damaged[i] = true
				break
			}
		}
	}
	for i := range idx.Segments {
		if damaged[i] {
			continue
		}
		if (i > 0 && damaged[i-1]) || (i+1 < len(idx.Segments) && damaged[i+1]) {
			idx.Segments[i].Issues = append(idx.Segments[i].Issues, model.Issue{
				Class:        model.IssuePropagated,
				Confidence:   model.ConfidenceInferred,
				SegmentURI:   idx.Segments[i].URI,
				SegmentIndex: i,
				PacketOffset: -1,
				PacketIndex:  -1,
				Detail:       "adjacent to a directly damaged segment",
				Source:       "runner.boundary",
			})
		}
	}
}

// RunConfig controls one streaming execution.
type RunConfig struct {
	// Workers is the bounded pool size (clamped to [1, MaxWorkers]).
	Workers int
	// StopAfter limits processed segments for interruption demos; 0 = all.
	StopAfter int
	// OutDir receives per-segment output files and the merged report.
	OutDir string
	// IndexPath is where updated progress is atomically written after a run.
	IndexPath string
}

// RunResult reports one execution for CLI rendering.
type RunResult struct {
	Processed int
	Skipped   int
	Failed    int
	// ResumeMillis is the timeline position at which work started, 0 for a
	// fresh run.
	ResumeMillis int64
	// ReportPath is the merged, manifest-ordered output report.
	ReportPath string
}

// Run executes pending segments from a previously built index. Already-done
// segments are never reprocessed; concurrent outputs are merged in manifest
// order. On cancellation only fully finished segments are marked done.
func Run(ctx context.Context, idx *index.Index, cfg RunConfig) (*RunResult, error) {
	if cfg.Workers <= 0 || cfg.Workers > MaxWorkers {
		cfg.Workers = MaxWorkers
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return nil, err
	}
	out := &RunResult{}
	for i := range idx.Segments {
		if idx.Segments[i].State == model.StateDone {
			out.Skipped++
		}
	}
	// Resume position is the timeline start of the first not-yet-done
	// segment. A fresh run (nothing done) starts at zero.
	for i := range idx.Segments {
		if idx.Segments[i].State != model.StateDone &&
			idx.Segments[i].State != model.StateMissing {
			out.ResumeMillis = idx.Segments[i].TimelineStartMs
			break
		}
	}

	jobs := make(chan int)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	processed := 0

	worker := func() {
		defer wg.Done()
		for i := range jobs {
			if err := ctx.Err(); err != nil {
				return
			}
			rec := &idx.Segments[i]
			if rec.State == model.StateDone || rec.State == model.StateMissing {
				continue
			}
			sum, err := processSegment(cfg.OutDir, rec)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				rec.State = model.StateFailed
				mu.Unlock()
				continue
			}
			mu.Lock()
			rec.Sha256 = sum
			rec.State = model.StateDone
			processed++
			mu.Unlock()
		}
	}
	for w := 0; w < cfg.Workers; w++ {
		wg.Add(1)
		go worker()
	}

	// dispatched counts only work items handed to the pool, so StopAfter is
	// deterministic regardless of how fast workers finish.
	dispatched := 0
feed:
	for i := range idx.Segments {
		rec := &idx.Segments[i]
		if rec.State == model.StateDone || rec.State == model.StateMissing {
			continue
		}
		if cfg.StopAfter > 0 && dispatched >= cfg.StopAfter {
			break feed
		}
		select {
		case <-ctx.Done():
			break feed
		case jobs <- i:
			dispatched++
		}
	}
	close(jobs)
	wg.Wait()

	out.Processed = processed
	for i := range idx.Segments {
		if idx.Segments[i].State == model.StateFailed {
			out.Failed++
		}
	}

	// Persist progress even on cancellation: failed/pending states are saved
	// verbatim, so nothing partial can be mistaken for complete.
	persistErr := idx.Save(cfg.IndexPath)
	_ = persistErr // callers may ignore when they reload the index explicitly

	reportPath, err := writeMergedReport(cfg.OutDir, idx)
	if err != nil {
		return out, err
	}
	out.ReportPath = reportPath
	if errors.Is(ctx.Err(), context.Canceled) {
		return out, ctx.Err()
	}
	return out, firstErr
}

// processSegment streams one segment into a deterministic per-segment output
// file and returns its content hash. The temp-file-then-rename pattern means a
// cancelled worker never leaves a result that looks finished.
func processSegment(outDir string, rec *index.SegmentRecord) (string, error) {
	if rec.AbsPath == "" {
		return "", errors.New("segment has no resolvable path: " + rec.URI)
	}
	in, err := os.Open(rec.AbsPath)
	if err != nil {
		return "", err
	}
	defer in.Close()

	finalPath := filepath.Join(outDir, segmentOutputName(rec.Index))
	tmpPath := finalPath + ".tmp"
	out, err := os.Create(tmpPath)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmpPath)
		return "", err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(tmpPath)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", err
	}
	return hashSegment(rec.AbsPath)
}

func segmentOutputName(i int) string {
	const digits = 6
	name := make([]byte, 0, digits+4)
	for shift := digits - 1; shift >= 0; shift-- {
		d := byte('0')
		if v := i / pow10(shift); v > 0 || shift == 0 {
			d = byte('0' + v%10)
		}
		name = append(name, d)
	}
	return string(append(name, ".out"...))
}

func pow10(n int) int {
	v := 1
	for i := 0; i < n; i++ {
		v *= 10
	}
	return v
}
