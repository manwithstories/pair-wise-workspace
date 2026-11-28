// Package pipeline wires the parse, calibrate and index stages through
// bounded channels. A slow index write applies backpressure all the way to
// the parsers, and total in-flight event memory is capped.
package pipeline

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"sort"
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
	Queue              int   // per-track channel capacity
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

// Writer is the index sink the merge stage writes to.
type Writer interface {
	Add(model.Event) error
	Pages() []index.PageMeta
	Close() error
	CloseAbort() error
}

// Run executes the pipeline. Each track is parsed and calibrated on its own
// goroutine, its events are sorted by corrected time, and a k-way merge feeds
// the index in global canonical order. Parse order within a file is not
// assumed, and the bounded channels apply backpressure from the slow index
// write back to the parsers.
func Run(ctx context.Context, f *manifest.File, w Writer, opt Options) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opt.Queue <= 0 {
		opt.Queue = 8
	}
	if opt.MaxMemoryMiB <= 0 {
		opt.MaxMemoryMiB = 64
	}
	m := f.Manifest

	rejected := map[int]error{}
	cals := make(map[int]*repair.Calibrator, len(m.Tracks))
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
		return res, fmt.Errorf("%d track(s) rejected during calibration: %w",
			len(rejected), firstRejection(rejected))
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := newSemaphore(opt.MaxMemoryMiB << 20)

	digest := make(map[int][32]byte, len(f.Inputs))
	for id, hexd := range f.Inputs {
		if d, err := parseHexDigest(hexd); err == nil {
			digest[id] = d
		}
	}

	trackChans := make([]chan model.Event, len(m.Tracks))
	var trackWG sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	setErr := func(err error) {
		if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
		cancel()
	}

	for i, t := range m.Tracks {
		ch := make(chan model.Event, opt.Queue)
		trackChans[i] = ch
		trackWG.Add(1)
		go func(t manifest.Track, path string, cal *repair.Calibrator, d [32]byte, ch chan<- model.Event) {
			defer trackWG.Done()
			defer close(ch)
			if err := parseAndCalibrate(runCtx, t, path, cal, d, ch, sem); err != nil {
				setErr(err)
			}
		}(t, m.Resolved[i], cals[t.TrackID], digest[t.TrackID], ch)
	}

	indexed, replayed := 0, 0
	var indexErr error
	stop := false
	emit := func(ev model.Event) bool {
		sem.release(ev.MemBytes())
		if stop || indexErr != nil {
			return !stop
		}
		if _, seen := opt.Skip[ev.Key()]; seen {
			replayed++
			return true
		}
		if err := w.Add(ev); err != nil {
			indexErr = err
			cancel()
			return false
		}
		indexed++
		if opt.InterruptAfterPage > 0 && len(w.Pages())-opt.StartPage >= opt.InterruptAfterPage {
			stop = true
			res.Interrupted = true
			cancel()
			return false
		}
		return true
	}
	merge(trackChans, emit)
	trackWG.Wait()

	res.Indexed, res.Replayed = indexed, replayed
	res.PeakBytes = sem.peakUsed()
	res.PeakMiB = (res.PeakBytes + (1 << 20) - 1) >> 20
	switch {
	case res.Interrupted:
		if err := w.CloseAbort(); err != nil {
			return res, err
		}
		return res, ErrInterrupted
	case indexErr != nil:
		return res, indexErr
	case firstErr != nil:
		return res, firstErr
	}
	if err := w.Close(); err != nil {
		return res, err
	}
	return res, nil
}

// trackWindow is the per-track reorder buffer. Flushes happen only when the
// window fills, so page composition depends solely on the input bytes and
// never on consumer timing.
const trackWindow = 256

// parseAndCalibrate streams one track through a fixed-size reorder window.
// Each buffered event holds a budgeted slot until the index stage releases
// it; when the budget is exhausted the acquire blocks, applying backpressure
// all the way back to the file reader without changing the flush sequence.
func parseAndCalibrate(ctx context.Context, t manifest.Track, path string, cal *repair.Calibrator,
	d [32]byte, ch chan<- model.Event, sem *semaphore) error {
	buf := make([]model.Event, 0, trackWindow)
	emit := func(evs []model.Event) error {
		sort.Slice(evs, func(i, j int) bool { return lessEvent(evs[i], evs[j]) })
		for _, ev := range evs {
			select {
			case ch <- ev:
			case <-ctx.Done():
				sem.release(ev.MemBytes())
				return ctx.Err()
			}
		}
		return nil
	}
	err := parse.ParseTrack(t, path, func(rec model.Record) error {
		ev, err := cal.Calibrate(rec)
		if err != nil {
			return err
		}
		ev.SourceDigest = d
		if err := sem.acquire(ctx, ev.MemBytes()); err != nil {
			return err
		}
		buf = append(buf, ev)
		if len(buf) >= trackWindow {
			half := buf[:trackWindow/2]
			rest := append([]model.Event(nil), buf[trackWindow/2:]...)
			out := append([]model.Event(nil), half...)
			buf = rest
			return emit(out)
		}
		return nil
	})
	if err != nil {
		for _, ev := range buf {
			sem.release(ev.MemBytes())
		}
		return err
	}
	return emit(buf)
}

// merge performs a k-way merge over per-track channels, each already sorted.
func merge(chans []chan model.Event, emit func(model.Event) bool) {
	h := &eventHeap{}
	heap.Init(h)
	for i, ch := range chans {
		if ev, ok := <-ch; ok {
			heap.Push(h, trackHead{ev: ev, id: i, ch: ch})
		}
	}
	for h.Len() > 0 {
		head := heap.Pop(h).(trackHead)
		if !emit(head.ev) {
			return
		}
		if ev, ok := <-head.ch; ok {
			heap.Push(h, trackHead{ev: ev, id: head.id, ch: head.ch})
		}
	}
}

func lessEvent(a, b model.Event) bool {
	if a.TimeNs != b.TimeNs {
		return a.TimeNs < b.TimeNs
	}
	if a.TrackID != b.TrackID {
		return a.TrackID < b.TrackID
	}
	if a.SourceOffset != b.SourceOffset {
		return a.SourceOffset < b.SourceOffset
	}
	return a.Seq < b.Seq
}

type trackHead struct {
	ev model.Event
	id int
	ch chan model.Event
}

type eventHeap []trackHead

func (h eventHeap) Len() int           { return len(h) }
func (h eventHeap) Less(i, j int) bool { return lessEvent(h[i].ev, h[j].ev) }
func (h eventHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *eventHeap) Push(x any)        { *h = append(*h, x.(trackHead)) }
func (h *eventHeap) Pop() any {
	old := *h
	n := len(old)
	v := old[n-1]
	*h = old[:n-1]
	return v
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
