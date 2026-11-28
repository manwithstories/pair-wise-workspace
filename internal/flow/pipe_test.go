package flow

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueueBoundsPeak(t *testing.T) {
	const cap = 4
	s, err := New(cap)
	if err != nil {
		t.Fatal(err)
	}
	// A consumer that observes every item but is deliberately slow; the
	// producer must never get more than cap items ahead.
	var consumed int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, err := s.Dequeue(context.Background())
			if err != nil {
				return
			}
			atomic.AddInt64(&consumed, 1)
			time.Sleep(200 * time.Microsecond)
		}
	}()
	for i := 0; i < 200; i++ {
		if err := s.Enqueue(context.Background(), Item{Seq: int64(i), Kind: "seg"}); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
		if got := s.Len(); got > cap {
			t.Fatalf("queue depth %d exceeded capacity %d", got, cap)
		}
	}
	s.Close()
	<-done
	st := s.Stats()
	if st.Peak > cap {
		t.Errorf("peak = %d, want <= %d", st.Peak, cap)
	}
	if st.Peak < 1 {
		t.Errorf("peak = %d, want at least 1", st.Peak)
	}
	if st.Enqueued != 200 || st.Dequeued != 200 {
		t.Errorf("enqueued/dequeued = %d/%d, want 200/200", st.Enqueued, st.Dequeued)
	}
	if st.BlockedNs <= 0 {
		t.Errorf("BlockedNs = %d, want > 0 for a slow consumer", st.BlockedNs)
	}
}

func TestSlowConsumerBackpressuresProducer(t *testing.T) {
	s, err := New(1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Enqueue(context.Background(), Item{Seq: 0}); err != nil {
		t.Fatal(err)
	}
	// The second enqueue must block until the consumer takes the first.
	blocked := make(chan struct{})
	go func() {
		close(blocked)
		if err := s.Enqueue(context.Background(), Item{Seq: 1}); err != nil {
			t.Errorf("enqueue: %v", err)
		}
	}()
	<-blocked
	select {
	case <-waitDone(t, func() bool { return s.Len() == 2 }):
		t.Fatal("producer was not blocked by the full queue")
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := s.Dequeue(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(2 * time.Second)
	for s.Len() != 1 {
		select {
		case <-deadline:
			t.Fatal("producer never resumed after room appeared")
		default:
			time.Sleep(time.Millisecond)
		}
	}
}

func TestDequeueUnblocksOnCancel(t *testing.T) {
	s, err := New(2)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = s.Dequeue(ctx)
	if err == nil {
		t.Fatal("empty dequeue with deadline returned no error")
	}
	if time.Since(start) > time.Second {
		t.Fatal("dequeue did not unblock on cancellation")
	}
}

func TestEnqueueUnblocksOnCancel(t *testing.T) {
	s, err := New(1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Enqueue(context.Background(), Item{Seq: 0}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.Enqueue(ctx, Item{Seq: 1}); err == nil {
		t.Fatal("blocked enqueue with deadline returned no error")
	}
}

func TestCloseDrainsThenFails(t *testing.T) {
	s, err := New(2)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Enqueue(context.Background(), Item{Seq: 1}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	it, err := s.Dequeue(context.Background())
	if err != nil || it.Seq != 1 {
		t.Fatalf("drain returned %+v, %v", it, err)
	}
	if _, err := s.Dequeue(context.Background()); err == nil {
		t.Fatal("dequeue after drain returned no error")
	}
	if err := s.Enqueue(context.Background(), Item{Seq: 2}); err == nil {
		t.Fatal("enqueue after close succeeded")
	}
}

func TestConcurrentProducersStayBounded(t *testing.T) {
	const cap = 4
	const producers = 8
	const perProducer = 50
	s, err := New(cap)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for i := 0; i < perProducer; i++ {
				if err := s.Enqueue(context.Background(), Item{Seq: int64(p*perProducer + i)}); err != nil {
					t.Errorf("enqueue: %v", err)
					return
				}
			}
		}(p)
	}
	var consumed int
	for consumed < producers*perProducer {
		if _, err := s.Dequeue(context.Background()); err != nil {
			t.Fatalf("dequeue: %v", err)
		}
		consumed++
	}
	wg.Wait()
	s.Close()
	if st := s.Stats(); st.Peak > cap {
		t.Errorf("peak = %d, want <= %d", st.Peak, cap)
	}
}

func TestNewRejectsNonPositiveCapacity(t *testing.T) {
	for _, c := range []int{0, -1} {
		if _, err := New(c); err == nil {
			t.Errorf("New(%d) succeeded", c)
		}
	}
}

// waitDone polls cond in the background and closes the returned channel when
// it becomes true. It is a test helper, not a production primitive.
func waitDone(t *testing.T, cond func() bool) <-chan struct{} {
	t.Helper()
	ch := make(chan struct{})
	go func() {
		for !cond() {
			time.Sleep(time.Microsecond)
		}
		close(ch)
	}()
	return ch
}
