package stream

import (
	"context"
	"sync"
	"testing"
	"time"

	"archivecheck/internal/media"
)

func TestBudgetPeakAndRelease(t *testing.T) {
	b, err := NewBudget(10)
	if err != nil {
		t.Fatal(err)
	}
	if !b.TryAcquire(6) || b.TryAcquire(5) {
		t.Fatal("TryAcquire accounting wrong")
	}
	if used, peak := b.Usage(); used != 6 || peak != 6 {
		t.Fatalf("used=%d peak=%d", used, peak)
	}
	b.Release(6)
	if !b.TryAcquire(10) {
		t.Fatal("full budget should be acquirable after release")
	}
	b.Release(100) // over-release clamps
	if used, _ := b.Usage(); used != 0 {
		t.Fatalf("used=%d after over-release", used)
	}
}

func TestBudgetCancelReleasesNothing(t *testing.T) {
	b, _ := NewBudget(4)
	if err := b.Acquire(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Acquire(ctx, 1) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	err := <-done
	f, ok := media.AsFault(err)
	if !ok || f.Code != media.FaultCanceled || !f.Recoverable {
		t.Fatalf("err=%v", err)
	}
	if used, _ := b.Usage(); used != 4 {
		t.Fatalf("canceled acquisition reserved bytes: %d", used)
	}
}

func TestBudgetCloseWakesWaiters(t *testing.T) {
	b, _ := NewBudget(1)
	_ = b.Acquire(context.Background(), 1)
	var wg sync.WaitGroup
	wg.Add(1)
	var got error
	go func() {
		defer wg.Done()
		got = b.Acquire(context.Background(), 1)
	}()
	time.Sleep(20 * time.Millisecond)
	b.Close()
	wg.Wait()
	if f, ok := media.AsFault(got); !ok || f.Code != media.FaultCanceled {
		t.Fatalf("err=%v", got)
	}
}

func TestNewBudgetRejectsNonPositive(t *testing.T) {
	if _, err := NewBudget(0); err == nil {
		t.Fatal("zero budget accepted")
	}
}
