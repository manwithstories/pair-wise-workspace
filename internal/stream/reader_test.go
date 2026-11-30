package stream

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// mapSource serves unit bodies by number and copy index.
type mapSource struct {
	mu      sync.Mutex
	bodies  map[int][][]byte
	fetches int
}

func (m *mapSource) Fetch(ctx context.Context, u Unit, c int) ([]byte, error) {
	m.mu.Lock()
	m.fetches++
	m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	copies, ok := m.bodies[u.Number]
	if !ok || c >= len(copies) || copies[c] == nil {
		return nil, errors.New("gone")
	}
	return copies[c], nil
}

func (m *mapSource) Copies(u Unit) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies[u.Number])
}

func makeUnits(n int, size int) []Unit {
	units := make([]Unit, n)
	for i := range units {
		units[i] = Unit{Number: i + 1, Offset: uint64(i * size), Size: uint32(size), TrackID: 1}
	}
	return units
}

func TestReaderPassesAllUnits(t *testing.T) {
	src := &mapSource{bodies: map[int][][]byte{}}
	units := makeUnits(10, 32)
	for _, u := range units {
		src.bodies[u.Number] = [][]byte{bytes.Repeat([]byte{byte(u.Number)}, 32)}
	}
	var got [][]byte
	sink := SinkFunc(func(ctx context.Context, u Unit, b []byte) error {
		got = append(got, append([]byte(nil), b...))
		return nil
	})
	r, err := NewReader(src, units, sink, Options{BufferBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	stats, _, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 {
		t.Fatalf("sink got %d units", len(got))
	}
	if stats.PacketsRead != 10 || stats.BytesRead != 320 {
		t.Fatalf("stats = %+v", stats)
	}
	if stats.PeakBufferBytes > 64 {
		t.Fatalf("peak %d exceeded window 64", stats.PeakBufferBytes)
	}
	if r.Frontier() != 10 {
		t.Fatalf("frontier = %d", r.Frontier())
	}
}

func TestReaderBufferMustBePositive(t *testing.T) {
	_, err := NewReader(&mapSource{}, nil, SinkFunc(func(context.Context, Unit, []byte) error { return nil }), Options{})
	if err == nil {
		t.Fatal("expected error for zero buffer")
	}
}

func TestReaderRecoversDuplicate(t *testing.T) {
	src := &mapSource{bodies: map[int][][]byte{}}
	units := makeUnits(4, 16)
	for _, u := range units {
		if u.Number == 2 {
			// Primary unavailable, duplicate copy present.
			src.bodies[u.Number] = [][]byte{nil, bytes.Repeat([]byte{0xEE}, 16)}
			continue
		}
		src.bodies[u.Number] = [][]byte{bytes.Repeat([]byte{byte(u.Number)}, 16)}
	}
	var got []int
	sink := SinkFunc(func(ctx context.Context, u Unit, b []byte) error {
		got = append(got, u.Number)
		return nil
	})
	r, _ := NewReader(src, units, sink, Options{BufferBytes: 64})
	stats, _, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.PacketsRecovered != 1 {
		t.Fatalf("recovered = %d, want 1", stats.PacketsRecovered)
	}
	if stats.PacketsLost != 0 {
		t.Fatalf("lost = %d, want 0", stats.PacketsLost)
	}
	found := false
	for _, n := range got {
		if n == 2 {
			found = true
		}
	}
	if !found {
		t.Fatal("recovered unit must reach the sink")
	}
}

func TestReaderCountsUnrecoverableLoss(t *testing.T) {
	src := &mapSource{bodies: map[int][][]byte{}}
	units := makeUnits(5, 16)
	for _, u := range units {
		if u.Number == 3 {
			src.bodies[u.Number] = [][]byte{nil}
			continue
		}
		src.bodies[u.Number] = [][]byte{bytes.Repeat([]byte{byte(u.Number)}, 16)}
	}
	var mu sync.Mutex
	var got []int
	sink := SinkFunc(func(ctx context.Context, u Unit, b []byte) error {
		mu.Lock()
		got = append(got, u.Number)
		mu.Unlock()
		return nil
	})
	r, _ := NewReader(src, units, sink, Options{BufferBytes: 64})
	stats, _, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.PacketsLost != 1 {
		t.Fatalf("lost = %d", stats.PacketsLost)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, n := range got {
		if n == 3 {
			t.Fatal("lost unit must not reach the sink")
		}
	}
}

func TestReaderBackpressure(t *testing.T) {
	const n = 8
	src := &mapSource{bodies: map[int][][]byte{}}
	units := makeUnits(n, 32)
	for _, u := range units {
		src.bodies[u.Number] = [][]byte{bytes.Repeat([]byte{1}, 32)}
	}
	var inFlight int64
	var peak int64
	// The sink is slow: it holds bytes while sleeping, so the window can
	// only admit so many units before the producer blocks.
	sink := SinkFunc(func(ctx context.Context, u Unit, b []byte) error {
		cur := atomic.AddInt64(&inFlight, int64(len(b)))
		for {
			p := atomic.LoadInt64(&peak)
			if cur <= p || atomic.CompareAndSwapInt64(&peak, p, cur) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		atomic.AddInt64(&inFlight, -int64(len(b)))
		return nil
	})
	// Window 64 with bodies of 32 means at most two in flight; the reader
	// itself releases only after the sink returns.
	r, _ := NewReader(src, units, sink, Options{BufferBytes: 64})
	stats, _, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.PeakBufferBytes > 64 {
		t.Fatalf("peak %d exceeded 64", stats.PeakBufferBytes)
	}
	if stats.BackpressureEvents == 0 {
		t.Fatal("expected the producer to wait for the slow consumer")
	}
	if atomic.LoadInt64(&peak) > 64 {
		t.Fatalf("sink saw %d bytes in flight, above the window", peak)
	}
}

func TestReaderResumeFromFrontier(t *testing.T) {
	src := &mapSource{bodies: map[int][][]byte{}}
	units := makeUnits(10, 16)
	for _, u := range units {
		src.bodies[u.Number] = [][]byte{bytes.Repeat([]byte{byte(u.Number)}, 16)}
	}
	var got []int
	sink := SinkFunc(func(ctx context.Context, u Unit, b []byte) error {
		got = append(got, u.Number)
		return nil
	})
	r, _ := NewReader(src, units, sink, Options{BufferBytes: 64, ResumeFrom: 6})
	stats, _, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0] != 7 {
		t.Fatalf("resume delivered %v, want 7..10", got)
	}
	if stats.PacketsRead != 4 {
		t.Fatalf("packets read = %d", stats.PacketsRead)
	}
	if r.Frontier() != 10 {
		t.Fatalf("frontier = %d", r.Frontier())
	}
}

func TestReaderCancelReleases(t *testing.T) {
	src := &mapSource{bodies: map[int][][]byte{}}
	units := makeUnits(1000, 64)
	for _, u := range units {
		src.bodies[u.Number] = [][]byte{bytes.Repeat([]byte{1}, 64)}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var calls int64
	sink := SinkFunc(func(ctx context.Context, u Unit, b []byte) error {
		if atomic.AddInt64(&calls, 1) == 3 {
			cancel()
		}
		return nil
	})
	r, _ := NewReader(src, units, sink, Options{BufferBytes: 128})
	_, _, err := r.Run(ctx)
	if !errors.Is(err, ErrCanceled) {
		t.Fatalf("want ErrCanceled, got %v", err)
	}
	if r.Frontier() > 1000 {
		t.Fatal("frontier should not exceed the unit count")
	}
}

func TestReaderSinkErrorStops(t *testing.T) {
	src := &mapSource{bodies: map[int][][]byte{}}
	units := makeUnits(5, 16)
	for _, u := range units {
		src.bodies[u.Number] = [][]byte{bytes.Repeat([]byte{1}, 16)}
	}
	boom := errors.New("sink boom")
	sink := SinkFunc(func(context.Context, Unit, []byte) error { return boom })
	r, _ := NewReader(src, units, sink, Options{BufferBytes: 64})
	_, _, err := r.Run(context.Background())
	if !errors.Is(err, boom) {
		t.Fatalf("want sink error, got %v", err)
	}
}

func TestReaderCloseIsIdempotent(t *testing.T) {
	r, _ := NewReader(&mapSource{}, nil, SinkFunc(func(context.Context, Unit, []byte) error { return nil }), Options{BufferBytes: 8})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
}
