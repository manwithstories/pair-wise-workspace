// Package stream reads indexed sample data through a bounded window,
// applies backpressure to slow consumers, recovers from gaps and supports
// resuming from a confirmed boundary.
package stream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"mediascan/internal/fault"
)

// ErrClosed is returned after the stream has been closed.
var ErrClosed = errors.New("stream: closed")

// ErrCanceled is returned when the context ends before the work finishes.
var ErrCanceled = errors.New("stream: canceled")

// Stats is a point-in-time view of stream accounting.
type Stats struct {
	// PeakBufferBytes is the largest number of bytes ever held in the
	// in-flight window at once.
	PeakBufferBytes int64
	// BytesRead is the total sample bytes copied to the sink.
	BytesRead int64
	// PacketsRead is the number of units successfully delivered.
	PacketsRead int64
	// PacketsLost is the number of units whose bytes were unavailable.
	PacketsLost int64
	// PacketsRecovered is the number of lost units later recovered from a
	// redundant copy.
	PacketsRecovered int64
	// BackpressureEvents counts how many times the fetcher waited for the
	// consumer to drain the window.
	BackpressureEvents int64
	// UnitsKeptStable is the highest contiguous unit number whose fate was
	// settled (delivered or declared lost).
	UnitsKeptStable int64
}

// Unit is one independently transportable piece of media: normally one
// sample, possibly with redundant copies supplied by the source.
type Unit struct {
	Number  int // 1-based sample number in its track
	Offset  uint64
	Size    uint32
	TrackID uint32
}

// Source supplies unit bodies. A Source may legitimately fail to provide
// bytes for some units (loss); the reader then tries redundant copies.
type Source interface {
	// Fetch returns the body for unit u from copy index c. It must honour
	// ctx and must not return more than u.Size bytes.
	Fetch(ctx context.Context, u Unit, copyIndex int) ([]byte, error)
	// Copies reports how many sources hold this unit.
	Copies(u Unit) int
}

// Sink consumes bytes. Write must copy what it needs; the buffer is
// recycled once Write returns.
type Sink interface {
	Write(ctx context.Context, u Unit, b []byte) error
}

// SinkFunc adapts a function to Sink.
type SinkFunc func(ctx context.Context, u Unit, b []byte) error

func (f SinkFunc) Write(ctx context.Context, u Unit, b []byte) error { return f(ctx, u, b) }

// Options bounds a Reader.
type Options struct {
	// BufferBytes is the maximum in-flight byte window. It must be positive.
	BufferBytes int64
	// ResumeFrom starts at the first unit whose number is greater than this.
	ResumeFrom int
}

// Reader copies units through a bounded window. A fetcher goroutine reads
// ahead only while the window has credit; the consumer releases credit
// after the sink returns. When the sink is slow, the window fills and the
// fetcher blocks, which is the backpressure the consumer observes.
type Reader struct {
	src    Source
	units  []Unit
	window int64
	sink   Sink
	resume int

	mu        sync.Mutex
	cond      *sync.Cond
	closed    bool
	held      int64
	peak      int64
	stats     Stats
	frontier  int
	losses    []fault.Fault
	latencies []int64

	sinkErr error
}

// NewReader builds a Reader over units.
func NewReader(src Source, units []Unit, sink Sink, opts Options) (*Reader, error) {
	if opts.BufferBytes <= 0 {
		return nil, fmt.Errorf("stream: buffer-bytes must be positive, got %d", opts.BufferBytes)
	}
	r := &Reader{
		src:    src,
		units:  units,
		window: opts.BufferBytes,
		sink:   sink,
		resume: opts.ResumeFrom,
	}
	r.cond = sync.NewCond(&r.mu)
	return r, nil
}

// item is one fetched unit handed from the fetcher to the consumer.
type item struct {
	u         Unit
	body      []byte
	recovered bool
	lost      bool
	// started is when the fetcher began waiting for window credit. The
	// consumer records the elapsed time when the sink returns, giving an
	// end-to-end per-unit latency that grows under backpressure.
	started time.Time
}

// Run copies every unit up to the end of the list, or stops at the first
// error or cancellation. It returns the accumulated stats and any located
// loss faults.
func (r *Reader) Run(ctx context.Context) (Stats, []fault.Fault, error) {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			r.mu.Lock()
			r.mu.Unlock()
			r.cond.Broadcast()
		case <-done:
		}
	}()
	defer close(done)
	defer r.Close()

	// The channel carries at most one unit per 64 bytes of window, capped
	// by the unit count. Its depth is only a scheduling hint: the real
	// memory bound is the byte credit taken before each fetch, so a small
	// window still limits in-flight bytes.
	depth := int(r.window / 64)
	if depth < 1 {
		depth = 1
	}
	if depth > len(r.units) && len(r.units) > 0 {
		depth = len(r.units)
	}
	if depth > 1024 {
		depth = 1024
	}
	items := make(chan item, depth)
	var produceErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(items)
		produceErr = r.produce(ctx, items)
	}()

	var runErr error
	for it := range items {
		if runErr != nil {
			// Drain so the fetcher can finish and release its window.
			r.release(int64(len(it.body)))
			continue
		}
		if it.lost {
			r.recordLoss(it.u)
			r.release(int64(it.u.Size))
			continue
		}
		if it.recovered {
			r.mu.Lock()
			r.stats.PacketsRecovered++
			r.mu.Unlock()
		}
		err := r.sink.Write(ctx, it.u, it.body)
		r.observe(it, time.Since(it.started))
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			r.release(int64(len(it.body)))
		}
		if err != nil {
			runErr = err
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				runErr = ErrCanceled
			}
			continue
		}
		r.mu.Lock()
		r.stats.BytesRead += int64(len(it.body))
		r.stats.PacketsRead++
		if it.u.Number > r.frontier {
			r.frontier = it.u.Number
		}
		r.stats.UnitsKeptStable = int64(r.frontier)
		r.mu.Unlock()
	}
	wg.Wait()

	r.mu.Lock()
	stats := r.stats
	stats.UnitsKeptStable = int64(r.frontier)
	losses := append([]fault.Fault(nil), r.losses...)
	r.mu.Unlock()

	if runErr != nil {
		return stats, losses, runErr
	}
	if produceErr != nil {
		return stats, losses, produceErr
	}
	return stats, losses, nil
}

// produce fetches units in order and sends them to the consumer. Window
// credit is taken before each fetch and released by the consumer.
func (r *Reader) produce(ctx context.Context, out chan<- item) error {
	for _, u := range r.units {
		if u.Number <= r.resume {
			continue
		}
		if err := ctx.Err(); err != nil {
			return ErrCanceled
		}
		started := time.Now()
		if err := r.reserve(ctx, int64(u.Size)); err != nil {
			return err
		}
		body, recovered, lost, err := r.fetchWithRetry(ctx, u)
		if err != nil {
			r.release(int64(u.Size))
			return err
		}
		it := item{u: u, body: body, recovered: recovered, lost: lost, started: started}
		if !r.trySend(out, it) {
			// The consumer has not drained the previous unit yet. This is the
			// moment backpressure is applied: the fetcher blocks until the
			// sink returns, holding at most the window's worth of bytes.
			r.mu.Lock()
			r.stats.BackpressureEvents++
			r.mu.Unlock()
			if !r.send(ctx, out, it) {
				r.release(int64(u.Size))
				return ErrCanceled
			}
		}
	}
	return nil
}

// trySend performs a non-blocking send.
func (r *Reader) trySend(out chan<- item, it item) bool {
	select {
	case out <- it:
		return true
	default:
		return false
	}
}

// send blocks until the item is delivered or ctx ends.
func (r *Reader) send(ctx context.Context, out chan<- item, it item) bool {
	select {
	case out <- it:
		return true
	case <-ctx.Done():
		return false
	}
}

// reserve blocks until n bytes fit under the window, or ctx ends.
func (r *Reader) reserve(ctx context.Context, n int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	waited := false
	for r.held+n > r.window && r.held > 0 {
		if r.closed {
			return ErrClosed
		}
		if ctx.Err() != nil {
			return ErrCanceled
		}
		waited = true
		r.cond.Wait()
	}
	if waited {
		r.stats.BackpressureEvents++
	}
	r.held += n
	if r.held > r.peak {
		r.peak = r.held
	}
	r.stats.PeakBufferBytes = r.peak
	return nil
}

func (r *Reader) release(n int64) {
	r.mu.Lock()
	r.held -= n
	if r.held < 0 {
		r.held = 0
	}
	r.cond.Broadcast()
	r.mu.Unlock()
}

// observe records a delivered unit's end-to-end latency, including time
// spent waiting for window credit. Losing units report their duration as
// zero so the timing sample count matches delivered packets.
func (r *Reader) observe(it item, d time.Duration) {
	r.mu.Lock()
	r.latencies = append(r.latencies, d.Microseconds())
	r.mu.Unlock()
}

// Latencies returns the per-unit end-to-end latencies in microseconds.
func (r *Reader) Latencies() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.latencies...)
}

// recordLoss counts a unit nobody could supply and marks it as an error
// range in the shared fault model.
func (r *Reader) recordLoss(u Unit) {
	r.mu.Lock()
	r.stats.PacketsLost++
	r.losses = append(r.losses, fault.New(fault.KindGap,
		fmt.Sprintf("track %d unit %d unavailable in every copy", u.TrackID, u.Number)).
		At(u.TrackID, "", fault.ByteRange{Start: u.Offset, End: u.Offset + uint64(u.Size)}).AsError())
	r.mu.Unlock()
}

// fetchWithRetry tries the primary then redundant copies. A missing
// primary that a redundant copy replaces is recovery; a unit with no
// available copy is a loss.
func (r *Reader) fetchWithRetry(ctx context.Context, u Unit) (body []byte, recovered, lost bool, err error) {
	total := r.src.Copies(u)
	for c := 0; c < total; c++ {
		b, ferr := r.src.Fetch(ctx, u, c)
		if ferr == nil && int64(len(b)) == int64(u.Size) {
			return b, c > 0, false, nil
		}
		if ferr != nil && (errors.Is(ferr, context.Canceled) || errors.Is(ferr, context.DeadlineExceeded)) {
			return nil, false, false, ErrCanceled
		}
	}
	return nil, false, true, nil
}

// Frontier returns the highest contiguous delivered unit number.
func (r *Reader) Frontier() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.frontier
}

// Stats returns a snapshot.
func (r *Reader) Stats() Stats {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.stats
	s.UnitsKeptStable = int64(r.frontier)
	return s
}

// Close releases resources and wakes blocked fetchers. It is idempotent.
func (r *Reader) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.mu.Unlock()
	r.cond.Broadcast()
	return nil
}

var _ io.Closer = (*Reader)(nil)
