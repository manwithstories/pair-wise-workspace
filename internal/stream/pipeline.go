package stream

import (
	"context"
	"sync"

	"archivecheck/internal/media"
)

// Frame is one unit moving through the pipeline. Data is the encoded payload;
// a quarantined frame carries Fault and no Data so the consumer can record it
// without aborting the run.
type Frame struct {
	Index  int
	TimeNs int64
	Data   []byte
	SHA256 string
	Gaps   []string
	Fault  *media.Fault
	// Cost overrides the accounted bytes when set. Producers use it to include
	// decode buffers, not just the payload, in the in-flight budget.
	Cost int64
	// Skip marks a frame already persisted by an earlier run. It is neither
	// recomposed nor reconsumed, so resume work stays cheap.
	Skip bool
}

func (f Frame) bytes() int64 {
	if f.Cost > 0 {
		return f.Cost
	}
	return int64(len(f.Data))
}

// Generator renders one frame by index. A recoverable fault quarantines that
// frame; an unrecoverable fault stops the run.
type Generator func(ctx context.Context, index int) (Frame, error)

// Consumer persists one frame. It is called serially in index order.
type Consumer func(ctx context.Context, f Frame) error

// Stats is a snapshot of pipeline behaviour.
type Stats struct {
	Produced           int   `json:"produced"`
	Consumed           int   `json:"consumed"`
	Quarantined        int   `json:"quarantined"`
	PeakQueue          int   `json:"peak_queue"`
	PeakInFlightBytes  int64 `json:"peak_in_flight_bytes"`
	BackpressureEvents int   `json:"backpressure_events"`
	Canceled           bool  `json:"canceled"`
}

// Pipeline couples a bounded channel with a byte budget. Queue capacity is
// fixed at construction and never grows with the input length.
type Pipeline struct {
	Queue         int
	Budget        *Budget
	MaxFrameBytes int64
	// OnFault observes every recoverable fault; the frame still flows onward.
	OnFault func(*media.Fault)
}

func (p *Pipeline) queueDepth() int {
	if p.Queue <= 0 {
		return 1
	}
	return p.Queue
}

// errBox records the first fatal error from either side of the pipeline.
type errBox struct {
	mu  sync.Mutex
	err error
}

func (e *errBox) set(err error) {
	if err == nil {
		return
	}
	e.mu.Lock()
	if e.err == nil {
		e.err = err
	}
	e.mu.Unlock()
}

func (e *errBox) get() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.err
}

// Run streams Total frames from gen through consume. Cancelling ctx stops the
// producer, releases every reservation and returns a recoverable canceled
// fault. The returned error is the first fatal fault observed.
func (p *Pipeline) Run(ctx context.Context, total int, gen Generator, consume Consumer) (Stats, error) {
	if total < 0 || gen == nil || consume == nil {
		return Stats{}, media.NewFault(media.FaultInvalidManifest, media.StageStream,
			"pipeline needs total>=0, generator and consumer")
	}
	if p.Budget == nil {
		return Stats{}, media.NewFault(media.FaultInvalidManifest, media.StageStream,
			"pipeline needs a budget")
	}
	maxFrame := p.MaxFrameBytes
	if maxFrame <= 0 {
		maxFrame = media.MaxFrameBytes
	}
	if limit := p.Budget.Limit(); maxFrame > limit {
		maxFrame = limit
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan Frame, p.queueDepth())
	var stats Stats
	var produced, quarantined, peakQueue, backpressure int
	var fatal errBox
	var stopOnce sync.Once
	stop := func(err error) {
		fatal.set(err)
		stopOnce.Do(cancel)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(ch)
		for i := 0; i < total; i++ {
			if runCtx.Err() != nil {
				return
			}
			fr, err := gen(runCtx, i)
			if err != nil {
				if f, ok := media.AsFault(err); ok && f.Recoverable {
					quarantined++
					if p.OnFault != nil {
						p.OnFault(f)
					}
					fr = Frame{TimeNs: f.Span.StartNs, Fault: f}
				} else {
					stop(err)
					return
				}
			}
			fr.Index = i
			n := fr.bytes()
			if n > maxFrame {
				stop(media.NewFault(media.FaultFrameTooLarge, media.StageStream,
					"frame %d payload %d bytes exceeds %d", i, n, maxFrame).WithFrame(i))
				return
			}
			if n > 0 {
				if err := p.Budget.Acquire(runCtx, n); err != nil {
					if f, ok := media.AsFault(err); ok && f.Code == media.FaultCanceled {
						return // outer cancellation: no reservation was made
					}
					stop(err)
					return
				}
			}
			select {
			case ch <- fr:
				produced++
				if d := len(ch); d > peakQueue {
					peakQueue = d
				}
			case <-runCtx.Done():
				p.Budget.Release(n)
				return
			}
		}
	}()

	// Single consumer keeps output order deterministic and releases every
	// reservation exactly once, including on cancellation.
	for fr := range ch {
		if runCtx.Err() != nil {
			p.Budget.Release(fr.bytes())
			continue
		}
		if fr.Fault == nil && len(ch) == p.queueDepth() {
			backpressure++
		}
		if err := consume(runCtx, fr); err != nil {
			stop(err)
		}
		if fr.Fault == nil {
			stats.Consumed++
		}
		p.Budget.Release(fr.bytes())
	}
	wg.Wait()

	if err := fatal.get(); err != nil {
		return statsWith(stats, produced, quarantined, peakQueue, backpressure), err
	}
	if err := runCtx.Err(); err != nil {
		stats.Canceled = true
		return statsWith(stats, produced, quarantined, peakQueue, backpressure),
			media.NewFault(media.FaultCanceled, media.StageStream,
				"pipeline canceled after %d/%d frames", stats.Consumed, total).WithRecoverable(true)
	}
	_, peak := p.Budget.Usage()
	out := statsWith(stats, produced, quarantined, peakQueue, backpressure)
	out.PeakInFlightBytes = peak
	return out, nil
}

func statsWith(base Stats, produced, quarantined, peakQueue, backpressure int) Stats {
	base.Produced = produced
	base.Quarantined = quarantined
	base.PeakQueue = peakQueue
	base.BackpressureEvents = backpressure
	return base
}
