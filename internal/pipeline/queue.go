// Package pipeline streams rendered review frames through a byte-bounded
// buffer with backpressure, persists resumable checkpoints and provides a
// content-addressed source cache.
package pipeline

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrCanceled marks a producer that stopped because the context ended or the
// simulated interrupt limit was reached. The caller checks for it to decide
// exit code 75.
var ErrCanceled = errors.New("pipeline: producer canceled")

// Queue is a byte-bounded multi-producer/single-consumer buffer. The
// producer blocks while the queued payload bytes would exceed the cap, so a
// slow consumer creates backpressure instead of unbounded growth. A single
// record larger than the whole cap is admitted only into an empty queue;
// this keeps memory bounded without deadlocking on a large frame.
type Queue struct {
	mu       sync.Mutex
	cond     *sync.Cond
	items    []Record
	bytes    int
	peak     int
	capBytes int
	closed   bool
	canceled bool
}

// NewQueue builds a buffer limited to capBytes of PNG payload.
func NewQueue(capBytes int) *Queue {
	if capBytes < 1 {
		capBytes = 1 << 20
	}
	q := &Queue{capBytes: capBytes, items: make([]Record, 0, 16)}
	q.cond = sync.NewCond(&q.mu)
	return q
}

// Push blocks until there is room or the producer is canceled. It reports
// false when the push was abandoned, which the producer turns into
// ErrCanceled.
func (q *Queue) Push(ctx context.Context, rec Record) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for !q.canceled {
		if q.bytes+len(rec.PNG) <= q.capBytes || len(q.items) == 0 {
			break
		}
		q.cond.Wait()
	}
	if q.canceled || ctx.Err() != nil {
		return false
	}
	q.items = append(q.items, rec)
	q.bytes += len(rec.PNG)
	if q.bytes > q.peak {
		q.peak = q.bytes
	}
	q.cond.Broadcast()
	return true
}

// Pop blocks for the next record. It returns false once the producer has
// closed and the queue is drained.
func (q *Queue) Pop() (Record, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.items) == 0 && !q.closed {
		q.cond.Wait()
	}
	if len(q.items) == 0 {
		return Record{}, false
	}
	rec := q.items[0]
	q.items = q.items[1:]
	q.bytes -= len(rec.PNG)
	q.cond.Broadcast()
	return rec, true
}

// CloseProducer signals end of stream; the consumer drains before exiting.
func (q *Queue) CloseProducer() {
	q.mu.Lock()
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

// Cancel wakes the producer and prevents further pushes. Queued records
// remain available to the consumer.
func (q *Queue) Cancel() {
	q.mu.Lock()
	q.canceled = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

// PeakBytes is the largest payload-byte total ever held in the queue.
func (q *Queue) PeakBytes() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.peak
}

// SleepConsumer applies the configured consumer delay, letting a test or
// demo model a slow disk without a real device.
func SleepConsumer(delay time.Duration) {
	if delay > 0 {
		time.Sleep(delay)
	}
}
