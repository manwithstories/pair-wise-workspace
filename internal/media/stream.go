package media

import (
	"context"
	"sync"
	"sync/atomic"
)

// QueueItem is one unit of work flowing through the bounded stream. Size is
// the accounted memory in bytes (coded payload plus a fixed per-item cost).
type QueueItem struct {
	Source     string
	TrackIndex int
	Segment    PlannedSegment
	Payload    []byte
	Size       int
	// Failed marks an item whose decode/analysis failed; the consumer must
	// not commit any partial output derived from it.
	Failed bool
	Err    *Error
}

// BoundedQueue is a memory-capped, context-aware work queue. Producers block
// (backpressure) when enqueueing would exceed the byte budget, and all
// blocked/queued work stops within a bounded interval when the context
// cancels. Accounting is exact: inflight bytes always equal the sum of
// sizes of items currently held in the queue.
type BoundedQueue struct {
	mu       sync.Mutex
	cond     *sync.Cond
	items    []QueueItem
	limit    int64
	inflight int64
	peak     int64
	closed   bool
	canceled atomic.Bool
}

// perItemOverhead accounts for the Go structure and slice headers so the
// cap reflects real retained memory, not just payload lengths.
const perItemOverhead = 256

// NewBoundedQueue creates a queue with the given hard byte limit.
func NewBoundedQueue(limitBytes int64) *BoundedQueue {
	if limitBytes <= 0 {
		limitBytes = 256 * 1024 * 1024
	}
	q := &BoundedQueue{limit: limitBytes}
	q.cond = sync.NewCond(&q.mu)
	return q
}

// InflightBytes returns the currently accounted queue memory.
func (q *BoundedQueue) InflightBytes() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.inflight
}

// PeakBytes returns the high-water mark of accounted queue memory.
func (q *BoundedQueue) PeakBytes() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.peak
}

// LimitBytes exposes the configured cap.
func (q *BoundedQueue) LimitBytes() int64 { return q.limit }

// Len reports the number of queued items.
func (q *BoundedQueue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

// Enqueue blocks until the item fits within the memory budget or the context
// cancels. A single item larger than the limit is rejected outright so the
// 256 MiB per-source cap can never be bypassed. On cancel nothing is
// retained and ErrCanceled is returned.
func (q *BoundedQueue) Enqueue(ctx context.Context, item QueueItem) error {
	if item.Size <= 0 {
		item.Size = len(item.Payload) + perItemOverhead
	}
	if int64(item.Size) > q.limit {
		return NewError(StageStream, KindMemoryLimit,
			"item exceeds bounded queue memory limit").WithSource(item.Source)
	}

	// A goroutine that wakes waiters on cancellation, then exits.
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			q.canceled.Store(true)
			q.cond.Broadcast()
		case <-stop:
		}
	}()
	defer close(stop)

	q.mu.Lock()
	for q.inflight+int64(item.Size) > q.limit && !q.closed && !q.canceled.Load() {
		q.cond.Wait()
	}
	if q.canceled.Load() || ctx.Err() != nil {
		q.mu.Unlock()
		return WrapError(StageStream, KindCanceled, "enqueue canceled", ErrCanceled)
	}
	if q.closed {
		q.mu.Unlock()
		return NewError(StageStream, KindCanceled, "queue closed")
	}
	q.items = append(q.items, item)
	q.inflight += int64(item.Size)
	if q.inflight > q.peak {
		q.peak = q.inflight
	}
	q.mu.Unlock()
	q.cond.Broadcast()
	return nil
}

// Dequeue blocks until an item is available, the context cancels, or the
// queue closes and fully drains. The bool is false only on shutdown with no
// remaining work, letting consumers exit their loop deterministically.
func (q *BoundedQueue) Dequeue(ctx context.Context) (QueueItem, bool) {
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			q.canceled.Store(true)
			q.cond.Broadcast()
		case <-stop:
		}
	}()
	defer close(stop)

	q.mu.Lock()
	for len(q.items) == 0 && !q.closed && !q.canceled.Load() {
		q.cond.Wait()
	}
	if len(q.items) == 0 {
		q.mu.Unlock()
		return QueueItem{}, false
	}
	item := q.items[0]
	q.items = q.items[1:]
	q.inflight -= int64(item.Size)
	q.mu.Unlock()
	q.cond.Broadcast()
	return item, true
}

// Close marks the queue shut and wakes every waiter. Items already queued
// remain available to Dequeue so committed work is never silently dropped.
func (q *BoundedQueue) Close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
	}
	q.mu.Unlock()
	q.cond.Broadcast()
}

// Cancel forces bounded shutdown: waiters stop and no new items are accepted,
// while already-queued items stay readable for orderly drain.
func (q *BoundedQueue) Cancel() {
	q.canceled.Store(true)
	q.cond.Broadcast()
}
