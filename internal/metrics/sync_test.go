package metrics

import (
	"testing"

	"mediascan/internal/clock"
	"mediascan/internal/fault"
	"mediascan/internal/metadata"
)

func TestNearest(t *testing.T) {
	xs := []int64{0, 100, 300, 1000}
	cases := []struct {
		target int64
		want   int
	}{
		{50, 0}, {150, 1}, {200, 1}, {250, 2}, {650, 2}, {5000, 3}, {-5, 0},
	}
	for _, c := range cases {
		if got := nearest(xs, c.target); got != c.want {
			t.Fatalf("nearest(%d) = %d, want %d", c.target, got, c.want)
		}
	}
}

func TestPairsFromSamples(t *testing.T) {
	video := &TrackTimeline{TrackID: 1, Timescale: 90000, DTS: []int64{0, 3000, 6000}}
	audio := &TrackTimeline{TrackID: 2, Timescale: 48000, DTS: []int64{0, 1024, 2048, 3072}}
	pairs := PairsFromSamples(video, audio)
	if len(pairs) != 3 {
		t.Fatalf("pairs = %d", len(pairs))
	}
	// 3000/90000 = 33333us; nearest audio is 3072/48000 = 64000us? No:
	// 1024/48000=21333, 2048/48000=42666. 33333 is nearer 42666 (9333) than
	// 21333 (12000).
	if pairs[1].AudioMicros != 42666 {
		t.Fatalf("pair1 audio = %d", pairs[1].AudioMicros)
	}
	if pairs[1].AbsError != 42666-33333 {
		t.Fatalf("pair1 error = %d", pairs[1].AbsError)
	}
}

func TestSummarizePercentiles(t *testing.T) {
	var pairs []Pair
	// 100 pairs with errors 1..100 microseconds.
	for i := 1; i <= 100; i++ {
		pairs = append(pairs, Pair{AbsError: int64(i)})
	}
	rep := Summarize(pairs)
	if rep.P50 != 50 {
		t.Fatalf("p50 = %d", rep.P50)
	}
	if rep.P95 != 95 {
		t.Fatalf("p95 = %d", rep.P95)
	}
	if rep.P99 != 99 {
		t.Fatalf("p99 = %d", rep.P99)
	}
	if rep.Max != 100 {
		t.Fatalf("max = %d", rep.Max)
	}
	if rep.Mean != 50 {
		t.Fatalf("mean = %d", rep.Mean)
	}
	if rep.Within40ms != 100 {
		t.Fatalf("within40 = %d", rep.Within40ms)
	}
}

func TestSummarizeEmpty(t *testing.T) {
	rep := Summarize(nil)
	if rep.P95 != 0 || rep.Max != 0 {
		t.Fatalf("empty report = %+v", rep)
	}
}

func TestSummarizeCountsDrift(t *testing.T) {
	pairs := []Pair{
		{AbsError: 10_000},
		{AbsError: 41_000},
		{AbsError: 40_000},
	}
	rep := Summarize(pairs)
	if rep.Within40ms != 2 {
		t.Fatalf("within40 = %d, want 2", rep.Within40ms)
	}
	fs := FaultsFromSync(rep)
	if len(fs) != 1 {
		t.Fatalf("faults = %d, want 1", len(fs))
	}
	if fs[0].Kind != fault.KindMetadata {
		t.Fatalf("fault kind = %s", fs[0].Kind)
	}
}

func TestPairsFromEvents(t *testing.T) {
	events := []metadata.Event{
		{Kind: metadata.KindSEI, TrackID: 1, Point: pointAt(0)},
		{Kind: metadata.KindSEI, TrackID: 1, Point: pointAt(1_000_000)},
		{Kind: metadata.KindID3, TrackID: 2, Point: pointAt(0)},
		{Kind: metadata.KindID3, TrackID: 2, Point: pointAt(1_010_000)},
	}
	pairs := PairsFromEvents(events)
	if len(pairs) != 2 {
		t.Fatalf("pairs = %d", len(pairs))
	}
	if pairs[1].AbsError != 10_000 {
		t.Fatalf("pair1 error = %d", pairs[1].AbsError)
	}
}

func TestLatencyPercentile(t *testing.T) {
	var l LatencySamples
	for i := 1; i <= 1000; i++ {
		l.Add(int64(i))
	}
	if got := l.Percentile(95); got != 950 {
		t.Fatalf("p95 = %d", got)
	}
	if got := l.Max(); got != 1000 {
		t.Fatalf("max = %d", got)
	}
	if l.Len() != 1000 {
		t.Fatalf("len = %d", l.Len())
	}
}

func TestPercentileSingle(t *testing.T) {
	if got := percentile([]int64{7}, 95); got != 7 {
		t.Fatalf("single = %d", got)
	}
	if got := percentile(nil, 95); got != 0 {
		t.Fatalf("empty = %d", got)
	}
}

func TestAbs64(t *testing.T) {
	if abs64(-5) != 5 || abs64(5) != 5 || abs64(0) != 0 {
		t.Fatal("abs64 wrong")
	}
}

func pointAt(micros int64) clock.Point { return clock.Point{Micros: micros} }
