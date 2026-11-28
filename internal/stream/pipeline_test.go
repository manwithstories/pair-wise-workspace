package stream

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"archivecheck/internal/media"
)

func genConst(size int) Generator {
	return func(ctx context.Context, i int) (Frame, error) {
		return Frame{Data: make([]byte, size), TimeNs: int64(i)}, nil
	}
}

func TestPipelineBoundedQueueAndBackpressure(t *testing.T) {
	b, _ := NewBudget(int64(256))
	p := &Pipeline{Queue: 2, Budget: b, MaxFrameBytes: 64}
	var maxSeen atomic.Int64
	consume := func(ctx context.Context, f Frame) error {
		time.Sleep(200 * time.Microsecond)
		return nil
	}
	// producer counts live queue depth via instrumentation on budget peak
	stats, err := p.Run(context.Background(), 50, genConst(32), consume)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if stats.Consumed != 50 || stats.Quarantined != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	if stats.PeakQueue > 2 {
		t.Fatalf("queue grew to %d, cap 2", stats.PeakQueue)
	}
	if stats.PeakInFlightBytes > 256 {
		t.Fatalf("in-flight %d exceeds 256", stats.PeakInFlightBytes)
	}
	if stats.BackpressureEvents == 0 {
		t.Fatal("slow consumer should trigger backpressure")
	}
	maxSeen.Store(int64(stats.PeakQueue))
}

func TestPipelineCancelReleasesBudget(t *testing.T) {
	b, _ := NewBudget(128)
	p := &Pipeline{Queue: 2, Budget: b, MaxFrameBytes: 64}
	ctx, cancel := context.WithCancel(context.Background())
	consume := func(ctx context.Context, f Frame) error {
		cancel() // cancel mid-run
		return nil
	}
	stats, err := p.Run(ctx, 1000, genConst(64), consume)
	f, ok := media.AsFault(err)
	if !ok || !f.Recoverable {
		t.Fatalf("want recoverable cancel, got %v", err)
	}
	if stats.Consumed > 5 {
		t.Fatalf("kept consuming after cancel: %d", stats.Consumed)
	}
	if used, _ := b.Usage(); used != 0 {
		t.Fatalf("budget leaked %d bytes after cancel", used)
	}
}

func TestPipelineQuarantinesRecoverableFaults(t *testing.T) {
	b, _ := NewBudget(1 << 20)
	p := &Pipeline{Queue: 2, Budget: b}
	var faults atomic.Int32
	p.OnFault = func(*media.Fault) { faults.Add(1) }
	gen := func(ctx context.Context, i int) (Frame, error) {
		if i%3 == 0 {
			return Frame{}, media.NewFault(media.FaultHashMismatch, media.StageStream, "bad %d", i).
				WithFrame(i).WithRecoverable(true)
		}
		return Frame{Data: []byte{1, 2, 3}}, nil
	}
	var quarantined int
	consume := func(ctx context.Context, f Frame) error {
		if f.Fault != nil {
			quarantined++
		}
		return nil
	}
	stats, err := p.Run(context.Background(), 9, gen, consume)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Quarantined != 3 || faults.Load() != 3 || quarantined != 3 {
		t.Fatalf("stats=%+v faults=%d seen=%d", stats, faults.Load(), quarantined)
	}
	if stats.Consumed != 6 {
		t.Fatalf("consumed=%d", stats.Consumed)
	}
}

func TestPipelineFatalStops(t *testing.T) {
	b, _ := NewBudget(1 << 20)
	p := &Pipeline{Queue: 2, Budget: b}
	boom := errors.New("disk gone")
	gen := func(ctx context.Context, i int) (Frame, error) {
		if i == 3 {
			return Frame{}, media.NewFault(media.FaultUnrecoverableIO, media.StageStream, "io").WithError(boom)
		}
		return Frame{Data: []byte{9}}, nil
	}
	stats, err := p.Run(context.Background(), 10, gen, func(context.Context, Frame) error { return nil })
	if !errors.Is(err, boom) {
		t.Fatalf("want wrapped io error, got %v", err)
	}
	if stats.Consumed >= 10 {
		t.Fatalf("consumed %d after fatal", stats.Consumed)
	}
}

func TestPipelineFrameTooLarge(t *testing.T) {
	b, _ := NewBudget(16)
	p := &Pipeline{Queue: 1, Budget: b, MaxFrameBytes: 8}
	stats, err := p.Run(context.Background(), 5, func(ctx context.Context, i int) (Frame, error) {
		return Frame{Data: make([]byte, 32)}, nil
	}, func(context.Context, Frame) error { return nil })
	f, ok := media.AsFault(err)
	if !ok || f.Code != media.FaultFrameTooLarge {
		t.Fatalf("err=%v stats=%+v", err, stats)
	}
	if used, _ := b.Usage(); used != 0 {
		t.Fatalf("leaked %d", used)
	}
}

func TestPipelineRejectsBadArgs(t *testing.T) {
	p := &Pipeline{}
	if _, err := p.Run(context.Background(), 1, genConst(1), func(context.Context, Frame) error { return nil }); err == nil {
		t.Fatal("nil budget accepted")
	}
}

func BenchmarkPipelineSmall(b *testing.B) {
	bud, _ := NewBudget(256 * 1024)
	p := &Pipeline{Queue: 4, Budget: bud, MaxFrameBytes: 4096}
	gen := genConst(2048)
	cons := func(context.Context, Frame) error { return nil }
	for i := 0; i < b.N; i++ {
		if _, err := p.Run(context.Background(), 200, gen, cons); err != nil {
			b.Fatal(fmt.Sprint(err))
		}
	}
}
