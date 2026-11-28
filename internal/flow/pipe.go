// Package flow provides a bounded stream with backpressure. Producers block
// once the queue is full; the peak queue depth is recorded and can never
// exceed the configured capacity, no matter how slow the consumer is.
package flow

import (
	"context"
	"sync"
	"time"

	"relayforge/internal/timebase"
)

// Item is one unit of work moving through the pipeline. Seq is the global
// ordering key; Payload is opaque to the stream.
type Item struct {
	Seq     int64
	Kind    string
	Payload any
}

// Stats is a consistent snapshot of stream counters.
type Stats struct {
	Enqueued  int64 `json:"enqueued"`
	Dequeued  int64 `json:"dequeued"`
	Peak      int   `json:"peak"`
	Capacity  int   `json:"capacity"`
	BlockedNs int64 `json:"blocked_ns"`
	Closed    bool  `json:"closed"`
}

// ErrClosed is returned by Enqueue after Close and by Dequeue once drained.
var ErrClosed = timebase.New(timebase.StageFlow, "stream-closed", "stream is closed")

// ErrCancelled is returned when the caller's context ends while blocked.
var ErrCancelled = timebase.New(timebase.StageFlow, "stream-cancelled", "stream wait cancelled")

// Stream is a bounded FIFO. It is safe for multiple producers and consumers.
// The mutex protects the slice; the condition variable is used only for
// waiting, never for data transfer, so counts and peak are exact.
type Stream struct {
	mu     sync.Mutex
	cond   *sync.Cond
	items  []Item
	cap    int
	peak   int
	closed bool
	stats  Stats
}

// New creates a stream with the given capacity. Capacity must be >= 1.
func New(capacity int) (*Stream, error) {
	if capacity <= 0 {
		return nil, timebase.New(timebase.StageFlow, "queue-invalid",
			"queue capacity must be positive, got %d", capacity)
	}
	s := &Stream{cap: capacity, items: make([]Item, 0, capacity)}
	s.stats.Capacity = capacity
	s.cond = sync.NewCond(&s.mu)
	return s, nil
}

// Capacity returns the fixed bound.
func (s *Stream) Capacity() int { return s.cap }

// Enqueue adds an item, blocking while the queue is full. Backpressure is the
// point of this type: memory use stays bounded by Capacity regardless of the
// consumer's pace.
func (s *Stream) Enqueue(ctx context.Context, item Item) error {
	start := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	blocked := false
	for len(s.items) >= s.cap && !s.closed {
		if !blocked {
			blocked = true
			defer func() { s.stats.BlockedNs += int64(time.Since(start)) }()
		}
		if err := s.waitLocked(ctx); err != nil {
			return err
		}
	}
	if s.closed {
		return ErrClosed
	}
	s.items = append(s.items, item)
	s.stats.Enqueued++
	if len(s.items) > s.peak {
		s.peak = len(s.items)
	}
	s.cond.Broadcast() // a slow producer may be waiting for room
	return nil
}

// Dequeue removes the oldest item. With a non-nil ctx it unblocks on
// cancellation instead of waiting forever for a producer.
func (s *Stream) Dequeue(ctx context.Context) (Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.items) == 0 && !s.closed {
		if err := s.waitLocked(ctx); err != nil {
			return Item{}, err
		}
	}
	if len(s.items) == 0 {
		return Item{}, ErrClosed
	}
	item := s.items[0]
	s.items[0] = Item{}
	s.items = s.items[1:]
	s.stats.Dequeued++
	s.cond.Broadcast() // wake a producer blocked on a full queue
	return item, nil
}

// TryDequeue removes the oldest item without blocking.
func (s *Stream) TryDequeue() (Item, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) == 0 {
		return Item{}, false
	}
	item := s.items[0]
	s.items[0] = Item{}
	s.items = s.items[1:]
	s.stats.Dequeued++
	s.cond.Broadcast()
	return item, true
}

// Len returns the current depth.
func (s *Stream) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

// Close wakes every waiter. Buffered items remain dequeueable; Enqueue then
// fails with ErrClosed.
func (s *Stream) Close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		s.cond.Broadcast()
	}
	s.mu.Unlock()
}

// Stats returns a consistent snapshot.
func (s *Stream) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.stats
	out.Peak = s.peak
	out.Closed = s.closed
	return out
}

// Peak returns the high-water mark of the queue depth.
func (s *Stream) Peak() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peak
}

// waitLocked blocks until the condition may have changed, a close happens or
// ctx ends. sync.Cond has no context support, so a short-lived goroutine
// broadcasts on cancellation; the waiter always re-checks its predicate.
//
// The cost of that goroutine is paid only while actually blocked, which is
// exactly the backpressure state we want to keep visible in timing stats.
func (s *Stream) waitLocked(ctx context.Context) error {
	if ctx == nil {
		s.cond.Wait()
		return nil
	}
	if err := ctx.Err(); err != nil {
		return ErrCancelled
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			s.cond.Broadcast()
		case <-done:
		}
	}()
	s.cond.Wait()
	close(done)
	if ctx.Err() != nil {
		return ErrCancelled
	}
	return nil
}
