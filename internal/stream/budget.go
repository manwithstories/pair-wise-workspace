// Package stream runs a bounded producer/consumer pipeline over a timeline.
// It enforces a byte quota on in-flight frames, applies backpressure to a slow
// consumer and releases every reservation on cancellation.
package stream

import (
	"context"
	"sync"

	"archivecheck/internal/media"
)

// Budget is a byte semaphore that blocks acquirers when the sum of live
// reservations would exceed Limit. It is safe for concurrent use.
type Budget struct {
	mu     sync.Mutex
	limit  int64
	used   int64
	peak   int64
	wait   chan struct{}
	closed bool
}

// NewBudget creates a quota. limit must be positive.
func NewBudget(limit int64) (*Budget, error) {
	if limit <= 0 {
		return nil, media.NewFault(media.FaultBudgetExceeded, media.StageStream,
			"budget limit %d must be positive", limit)
	}
	return &Budget{limit: limit, wait: make(chan struct{})}, nil
}

// Limit returns the configured ceiling.
func (b *Budget) Limit() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limit
}

// TryAcquire reserves n bytes without blocking. It returns false when the
// reservation would exceed the limit or the budget is closed.
func (b *Budget) TryAcquire(n int64) bool {
	if n <= 0 {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || n > b.limit-b.used {
		return false
	}
	b.used += n
	if b.used > b.peak {
		b.peak = b.used
	}
	return true
}

// Acquire reserves n bytes, waiting for space or context cancellation. A
// cancellation returns a recoverable canceled fault; no bytes are reserved.
func (b *Budget) Acquire(ctx context.Context, n int64) error {
	if n <= 0 {
		return media.NewFault(media.FaultBudgetExceeded, media.StageStream,
			"reservation %d must be positive", n)
	}
	b.mu.Lock()
	if n > b.limit {
		b.mu.Unlock()
		return media.NewFault(media.FaultBudgetExceeded, media.StageStream,
			"frame reservation %d exceeds budget %d", n, b.limit).WithRecoverable(true)
	}
	for {
		if b.closed {
			b.mu.Unlock()
			return media.NewFault(media.FaultCanceled, media.StageStream,
				"budget closed while reserving %d bytes", n).WithRecoverable(true)
		}
		if n <= b.limit-b.used {
			b.used += n
			if b.used > b.peak {
				b.peak = b.used
			}
			b.mu.Unlock()
			return nil
		}
		wake := b.wait
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return media.NewFault(media.FaultCanceled, media.StageStream,
				"canceled while reserving %d bytes", n).
				WithRecoverable(true).WithError(ctx.Err())
		case <-wake:
		}
		b.mu.Lock()
	}
}

// Release returns n reserved bytes. Releasing more than held is a programming
// error and is clamped to keep accounting at zero.
func (b *Budget) Release(n int64) {
	if n <= 0 {
		return
	}
	b.mu.Lock()
	if n > b.used {
		b.used = 0
	} else {
		b.used -= n
	}
	close(b.wait)
	b.wait = make(chan struct{})
	b.mu.Unlock()
}

// Close wakes all waiters and makes future acquisitions fail.
func (b *Budget) Close() {
	b.mu.Lock()
	if !b.closed {
		b.closed = true
		close(b.wait)
	}
	b.mu.Unlock()
}

// Usage reports current and peak reservations.
func (b *Budget) Usage() (used, peak int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used, b.peak
}
