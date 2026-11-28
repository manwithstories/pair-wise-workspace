package pipeline

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueueBackpressureBoundsMemory(t *testing.T) {
	q := NewQueue(3000)
	var peak int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			if v := int64(q.PeakBytes()); v > peak {
				atomic.StoreInt64(&peak, v)
			}
			rec, ok := q.Pop()
			if !ok {
				return
			}
			_ = rec
			time.Sleep(200 * time.Microsecond)
			if v := int64(q.PeakBytes()); v > peak {
				atomic.StoreInt64(&peak, v)
			}
		}
	}()
	for i := 0; i < 50; i++ {
		if !q.Push(t.Context(), Record{Index: i, PNG: make([]byte, 1000)}) {
			t.Fatal("push abandoned")
		}
	}
	q.CloseProducer()
	<-done
	if got := atomic.LoadInt64(&peak); got > 3000+1000 {
		t.Errorf("peak %d exceeded cap+one oversized record", got)
	}
}

func TestQueueCancelUnblocksProducer(t *testing.T) {
	q := NewQueue(100)
	ctx, cancel := context.WithCancel(context.Background())
	q.Push(context.Background(), Record{PNG: make([]byte, 100)})
	blocked := make(chan struct{})
	go func() {
		q.Push(context.Background(), Record{PNG: make([]byte, 100)})
		close(blocked)
	}()
	select {
	case <-blocked:
		t.Fatal("producer did not block on a full queue")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	q.Cancel()
	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("producer stayed blocked after cancel")
	}
	_ = ctx
}
