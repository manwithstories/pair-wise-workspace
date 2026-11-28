package media

import (
	"context"
	"testing"
	"time"
)

func TestBoundedQueueBasicAccounting(t *testing.T) {
	q := NewBoundedQueue(1024)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if err := q.Enqueue(ctx, QueueItem{Source: "a", Size: 100}); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}
	if q.InflightBytes() != 500 {
		t.Fatalf("inflight = %d, want 500", q.InflightBytes())
	}
	if q.PeakBytes() != 500 {
		t.Fatalf("peak = %d, want 500", q.PeakBytes())
	}
	for i := 0; i < 5; i++ {
		it, ok := q.Dequeue(ctx)
		if !ok || it.Size != 100 {
			t.Fatalf("dequeue %d failed: %+v %v", i, it, ok)
		}
	}
	if q.InflightBytes() != 0 {
		t.Fatalf("inflight after drain = %d, want 0", q.InflightBytes())
	}
}

func TestBoundedQueueRejectsOversizedItem(t *testing.T) {
	q := NewBoundedQueue(1024)
	err := q.Enqueue(context.Background(), QueueItem{Source: "big", Size: 2048})
	if err == nil {
		t.Fatal("oversized item must be rejected")
	}
	se, ok := AsError(err)
	if !ok || se.Kind != KindMemoryLimit || se.Source != "big" {
		t.Fatalf("wrong error: %v", err)
	}
	if q.Len() != 0 {
		t.Fatal("rejected item must not be queued")
	}
}

func TestBoundedQueueBackpressure(t *testing.T) {
	q := NewBoundedQueue(350)
	ctx := context.Background()
	// Fill to budget (3 * 100 = 300); a fourth (400) blocks, not fails.
	for i := 0; i < 3; i++ {
		_ = q.Enqueue(ctx, QueueItem{Size: 100})
	}
	acquired := make(chan error, 1)
	go func() {
		acquired <- q.Enqueue(ctx, QueueItem{Size: 100})
	}()
	// It must still be blocked after a short wait.
	select {
	case <-acquired:
		t.Fatal("enqueue should be blocked under backpressure")
	case <-time.After(50 * time.Millisecond):
	}
	if _, ok := q.Dequeue(ctx); !ok {
		t.Fatal("dequeue failed")
	}
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("blocked enqueue should succeed after drain: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked enqueue never released after drain")
	}
	if q.PeakBytes() > q.LimitBytes() {
		t.Fatalf("peak %d exceeded limit %d", q.PeakBytes(), q.LimitBytes())
	}
}

func TestBoundedQueueCancelBoundedExit(t *testing.T) {
	q := NewBoundedQueue(350)
	ctx, cancel := context.WithCancel(context.Background())
	for i := 0; i < 3; i++ {
		_ = q.Enqueue(context.Background(), QueueItem{Size: 100})
	}
	errCh := make(chan error, 1)
	go func() { errCh <- q.Enqueue(ctx, QueueItem{Size: 100}) }()
	time.Sleep(30 * time.Millisecond)
	start := time.Now()
	cancel()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("canceled enqueue must return error")
		}
		if se, ok := AsError(err); !ok || se.Kind != KindCanceled {
			t.Fatalf("expected canceled error, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not unblock producer within bounded time")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("cancel took too long: %v", elapsed)
	}
	// Already-queued items remain for orderly drain.
	if q.Len() != 3 {
		t.Fatalf("queued items dropped on cancel: len=%d", q.Len())
	}
	deadline, dlCancel := context.WithTimeout(context.Background(), time.Second)
	defer dlCancel()
	n := 0
	for {
		_, ok := q.Dequeue(deadline)
		if !ok {
			break
		}
		n++
	}
	if n != 3 {
		t.Fatalf("drained %d, want 3 retained items", n)
	}
}

func TestBoundedQueueFailedItemNotCommitted(t *testing.T) {
	q := NewBoundedQueue(1024)
	_ = q.Enqueue(context.Background(), QueueItem{
		Size: 64, Failed: true,
		Err: NewError(StageSilence, KindCorrupt, "decode failure").WithOffset(77),
	})
	it, ok := q.Dequeue(context.Background())
	if !ok || !it.Failed || it.Err == nil || it.Err.ByteOff != 77 {
		t.Fatalf("failed item provenance lost: %+v", it)
	}
	// The failed item still releases its accounted memory after dequeue.
	if q.InflightBytes() != 0 {
		t.Fatal("failed item memory not released")
	}
}
