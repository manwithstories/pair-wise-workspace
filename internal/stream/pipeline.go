// Package stream moves events between pipeline stages through bounded
// queues: a slow consumer blocks producers (backpressure) and memory stays
// bounded by the configured capacity.
package stream

import (
	"context"
	"errors"
	"sync/atomic"

	"relaycheck/internal/clock"
)

// Event is a unit of work passed between pipeline stages.
type Event struct {
	Seq       int64
	Node      string
	Track     string
	Kind      string // "frame", "segment", "cue"
	Rendition string
	Frame     int64
	Program   clock.Rational
	Keyframe  bool
	Payload   []byte
}

// ErrQueueClosed is returned when sending on a closed queue.
var ErrQueueClosed = errors.New("stream: queue closed")

// Queue is a bounded event queue. Send blocks while the queue is full, so a
// slow consumer throttles upstream stages. MaxObserved records the high
// water mark of occupancy for auditing the memory bound.
type Queue struct {
	ch     chan Event
	maxObs atomic.Int64
	closed atomic.Bool
}

// NewQueue builds a queue with the given capacity (>= 1).
func NewQueue(capacity int) *Queue {
	if capacity < 1 {
		capacity = 1
	}
	return &Queue{ch: make(chan Event, capacity)}
}

// Send enqueues an event, blocking while full. It returns early with the
// context error on cancellation or ErrQueueClosed after Close.
func (q *Queue) Send(ctx context.Context, ev Event) error {
	if q.closed.Load() {
		return ErrQueueClosed
	}
	select {
	case q.ch <- ev:
		if n := int64(len(q.ch)); n > q.maxObs.Load() {
			q.maxObs.Store(n)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Recv dequeues an event. The second result is false when the queue is
// closed and drained, or the context was cancelled.
func (q *Queue) Recv(ctx context.Context) (Event, bool) {
	select {
	case ev, ok := <-q.ch:
		return ev, ok
	case <-ctx.Done():
		return Event{}, false
	}
}

// Close marks the queue closed and closes the channel. Callers must ensure
// no Send is in flight (e.g. after producers finish).
func (q *Queue) Close() {
	if q.closed.CompareAndSwap(false, true) {
		close(q.ch)
	}
}

// Capacity returns the queue capacity.
func (q *Queue) Capacity() int { return cap(q.ch) }

// MaxObserved returns the maximum occupancy ever observed.
func (q *Queue) MaxObserved() int64 { return q.maxObs.Load() }
