// Package pipeline wires the parse, calibrate and index stages through
// bounded channels. A slow index write applies backpressure all the way to
// the parsers, and total in-flight event memory is capped.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"metaflow/internal/index"
	"metaflow/internal/manifest"
	"metaflow/internal/model"
	"metaflow/internal/parse"
	"metaflow/internal/repair"
)

// ErrInterrupted reports a deliberate mid-run stop; the CLI maps it to 75.
var ErrInterrupted = errors.New("interrupted after requested page count")

// Options configures one run.
type Options struct {
	Queue              int   // per-stage channel capacity
	MaxMemoryMiB       int64 // in-flight event budget, default 64
	InterruptAfterPage int   // stop after this many new pages (0 = never)
	StartPage          int   // pages already confirmed before this run
	// Skip carries the idempotency keys of already-confirmed events; they are
	// replayed but not re-indexed, so a crash can resume from any point.
	Skip map[model.Key]struct{}
}

// Result summarizes a run.
type Result struct {
	Indexed     int
	Replayed    int
	Rejected    map[int]error
	Interrupted bool
	PeakBytes   int64
	PeakMiB     int64
}

// Run executes the pipeline. The writer must already be positioned at
// StartPage. Events in Skip are counted as replayed and dropped before the
// index stage, which makes replay idempotent by source offset.
func Run(ctx context.Context, f *manifest.File, w *index.Writer, opt Options) (*Result, error) {
	if opt.Queue <= 0 {
		opt.Queue = 8
	}
	if opt.MaxMemoryMiB <= 0 {
		opt.MaxMemoryMiB = 64
	}
	budget := opt.MaxMemoryMiB << 20

	m := f.Manifest
	cals := make(map[int]*repair.Calibrator, len(m.Tracks))
	rejected := map[int]error{}
	for _, t := range m.Tracks {
		cal, err := repair.New(t, m.ProgramTimescale)
		if err != nil {
			rejected[t.TrackID] = err
			continue
		}
		cals[t.TrackID] = cal
	}
	res := &Result{Rejected: rejected}
	if len(rejected) > 0 {
		// Publication is blocked before any bytes are indexed.
		return res, fmt.Errorf("%d track(s) rejected during calibration: %v", len(rejected), firstRejection(rejected))
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	recCh := make(chan model.Record, opt.Queue)
	evCh := make(chan model.Event, opt.Queue)
	inputs := f.Inputs
	digest := make(map[int][32]byte, len(inputs))
	for id, hexd := range inputs {
		if d, err := parseHexDigest(hexd); err == nil {
			digest[id] = d
		}
	}
	sem := newSemaphore(budget)
	var peak int64
	var peakMu sync.Mutex

	var parseErr error
	var parseWG sync.WaitGroup
	parseWG.Add(1)
	go func() {
		defer parseWG.Done()
		defer close(recCh)
		for i, t := range m.Tracks {
			if _, ok := cals[t.TrackID]; !ok {
				continue
			}
			err := parse.ParseTrack(t, m.Resolved[i], func(rec model.Record) error {
				select {
				case recCh <- rec:
					return nil
				case <-runCtx.Done():
					return runCtx.Err()
				}
			})
			if err != nil {
				if runCtx.Err() != nil {
					return
				}
				parseErr = err
				return
			}
		}
	}()

	var calErr error
	var calWG sync.WaitGroup
	calWG.Add(1)
	go func() {
		defer calWG.Done()
		defer close(evCh)
		for rec := range recCh {
			cal, ok := cals[rec.TrackID]
			if !ok {
				continue
			}
			ev, err := cal.Calibrate(rec)
			if err != nil {
				if runCtx.Err() == nil {
					calErr = err
					cancel()
				}
				return
			}
			ev.SourceDigest = digest[rec.TrackID]
			cost := ev.MemBytes()
			if err := sem.acquire(runCtx, cost); err != nil {
				return
			}
			peakMu.Lock()
			if cur := sem.inUse(); cur > peak {
				peak = cur
			}
			peakMu.Unlock()
			select {
			case evCh <- ev:
			case <-runCtx.Done():
				sem.release(cost)
				return
			}
		}
	}()

	// Index stage: this goroutine is the slow consumer and drives backpressure.
	var indexErr error
	var pages int
	indexed, replayed := 0, 0
	for ev := range evCh {
		sem.release(ev.MemBytes())
		if res.Interrupted {
			continue // drain the producers after a deliberate stop
		}
		if _, seen := opt.Skip[ev.Key()]; seen {
			replayed++
			continue
		}
		if indexErr != nil {
			continue
		}
		if err := w.Add(ev); err != nil {
			indexErr = err
			cancel()
			continue
		}
		indexed++
		pages = len(w.Pages()) - opt.StartPage
		if opt.InterruptAfterPage > 0 && pages >= opt.InterruptAfterPage {
			res.Interrupted = true
			cancel()
		}
	}
	parseWG.Wait()
	calWG.Wait()

	res.Indexed, res.Replayed = indexed, replayed
	peakMu.Lock()
	res.PeakBytes = peak
	peakMu.Unlock()
	res.PeakMiB = (res.PeakBytes + (1 << 20) - 1) >> 20

	switch {
	case indexErr != nil:
		return res, indexErr
	case parseErr != nil:
		return res, parseErr
	case calErr != nil:
		return res, calErr
	case res.Interrupted:
		if err := w.CloseAbort(); err != nil {
			return res, err
		}
		return res, ErrInterrupted
	}
	if err := w.Close(); err != nil {
		return res, err
	}
	if len(rejected) > 0 {
		return res, fmt.Errorf("%d track(s) rejected during calibration: %v", len(rejected), firstRejection(rejected))
	}
	return res, nil
}

func firstRejection(m map[int]error) error {
	best := -1
	for id := range m {
		if best < 0 || id < best {
			best = id
		}
	}
	return m[best]
}
