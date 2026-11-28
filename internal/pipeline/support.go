package pipeline

import (
	"context"
	"fmt"
	"sync"
)

func parseHexDigest(s string) ([32]byte, error) {
	var out [32]byte
	if len(s) != 64 {
		return out, fmt.Errorf("bad digest length %d", len(s))
	}
	for i := 0; i < 32; i++ {
		var v byte
		for j := 0; j < 2; j++ {
			c := s[i*2+j]
			switch {
			case c >= '0' && c <= '9':
				v = v<<4 | (c - '0')
			case c >= 'a' && c <= 'f':
				v = v<<4 | (c - 'a' + 10)
			default:
				return out, fmt.Errorf("bad hex digit")
			}
		}
		out[i] = v
	}
	return out, nil
}

// semaphore bounds in-flight event bytes and is cancel-aware.
type semaphore struct {
	mu    sync.Mutex
	cond  *sync.Cond
	avail int64
	cap   int64
	peak  int64
}

func newSemaphore(n int64) *semaphore {
	s := &semaphore{avail: n, cap: n}
	s.cond = sync.NewCond(&s.mu)
	return s
}

func (s *semaphore) acquire(ctx context.Context, n int64) error {
	if n > s.cap {
		n = s.cap // one oversized event still progresses
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			s.cond.Broadcast()
			s.mu.Unlock()
		case <-stop:
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.avail < n {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.cond.Wait()
	}
	s.avail -= n
	if used := s.cap - s.avail; used > s.peak {
		s.peak = used
	}
	return nil
}

// tryAcquire takes a slot without blocking.
func (s *semaphore) tryAcquire(n int64) bool {
	if n > s.cap {
		n = s.cap
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.avail < n {
		return false
	}
	s.avail -= n
	if used := s.cap - s.avail; used > s.peak {
		s.peak = used
	}
	return true
}

func (s *semaphore) release(n int64) {
	s.mu.Lock()
	s.avail += n
	if s.avail > s.cap {
		s.avail = s.cap
	}
	if used := s.cap - s.avail; used > s.peak {
		s.peak = used
	}
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *semaphore) inUse() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cap - s.avail
}

// peakUsed returns the high-water mark of held bytes.
func (s *semaphore) peakUsed() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if used := s.cap - s.avail; used > s.peak {
		s.peak = used
	}
	return s.peak
}
