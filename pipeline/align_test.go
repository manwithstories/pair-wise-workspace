package pipeline

import (
	"crypto/sha256"
	"testing"

	"github.com/clearliu/archivectl/clock"
)

func sec(n int) clock.Nanosecond {
	return clock.Nanosecond(int64(n) * clock.NanosecondsPerSecond)
}

func ms(n int) clock.Nanosecond {
	return clock.Nanosecond(int64(n) * clock.NanosecondsPerMillisecond)
}

func buildLayers(t *testing.T, drift clock.Nanosecond, nSeg int, payload byte) map[string][]*LayerSegment {
	t.Helper()
	cfg := DefaultSegmentConfig()
	dur := sec(cfg.SegmentSeconds)
	names := []string{"low", "mid", "high"}
	layers := map[string][]*LayerSegment{}
	for li, name := range names {
		var segs []*LayerSegment
		for i := 0; i < nSeg; i++ {
			start := sec(i)
			if li != 0 {
				start += drift // mid/high shifted relative to low
			}
			body := make([]byte, 32)
			for j := range body {
				body[j] = payload + byte(i)
			}
			segs = append(segs, &LayerSegment{
				Rendition: name, Index: i, Start: start, Duration: dur, Bytes: body,
			})
		}
		layers[name] = segs
	}
	return layers
}

func TestFanInAlignedBoundaries(t *testing.T) {
	cfg := DefaultSegmentConfig()
	layers := buildLayers(t, 0, 6, 1)
	kfs := []clock.Nanosecond{sec(0), sec(1), sec(2), sec(3), sec(4), sec(5)}
	rep, err := FanIn(layers, kfs, cfg)
	if err != nil {
		t.Fatalf("aligned fan-in failed: %v", err)
	}
	if rep.SegmentCount < 6 {
		t.Fatalf("segment count = %d", rep.SegmentCount)
	}
	if rep.MaxBoundaryDrift != 0 {
		t.Fatalf("drift = %d, want 0", rep.MaxBoundaryDrift)
	}
	if rep.KeyframeHitRate() != 1 {
		t.Fatalf("keyframe hit rate = %v", rep.KeyframeHitRate())
	}
	if len(rep.PerSegment[0]) != 3 {
		t.Fatalf("expected 3 hashes per segment, got %d", len(rep.PerSegment[0]))
	}
}

func TestFanInRejectsDriftBeyondTolerance(t *testing.T) {
	cfg := DefaultSegmentConfig() // tolerance 1ms
	layers := buildLayers(t, ms(2), 6, 1)
	rep, err := FanIn(layers, nil, cfg)
	if err == nil {
		t.Fatal("expected boundary drift fault")
	}
	if clock.AsFault(err) == nil || rep.OK {
		t.Fatalf("want typed fault and OK=false")
	}
	if rep.MaxBoundaryDrift < ms(2) {
		t.Fatalf("recorded drift too small: %d", rep.MaxBoundaryDrift)
	}
}

func TestFanInAcceptsDriftInsideTolerance(t *testing.T) {
	cfg := DefaultSegmentConfig()
	layers := buildLayers(t, ms(1), 6, 1) // exactly at tolerance
	if _, err := FanIn(layers, nil, cfg); err != nil {
		t.Fatalf("1ms drift should pass: %v", err)
	}
}

func TestFanInDetectsSegmentCountMismatch(t *testing.T) {
	cfg := DefaultSegmentConfig()
	layers := buildLayers(t, 0, 6, 1)
	// Drop the last segment on one layer to simulate a cross-boundary loss.
	layers["high"] = layers["high"][:5]
	if _, err := FanIn(layers, nil, cfg); clock.AsFault(err) == nil {
		t.Fatal("expected segment-count mismatch fault")
	}
}

func TestPerSegmentHashesDeterministic(t *testing.T) {
	cfg := DefaultSegmentConfig()
	hashRun := func() map[int][]string {
		layers := buildLayers(t, 0, 6, 7)
		rep, err := FanIn(layers, nil, cfg)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int][]string{}
		for idx, hs := range rep.PerSegment {
			for _, h := range hs {
				out[idx] = append(out[idx], h.Hex)
			}
		}
		return out
	}
	first, second := hashRun(), hashRun()
	if len(first) != len(second) {
		t.Fatal("hash run length differs")
	}
	for idx := range first {
		if len(first[idx]) != len(second[idx]) {
			t.Fatalf("hash count differs at %d", idx)
		}
		for i := range first[idx] {
			if first[idx][i] != second[idx][i] {
				t.Fatalf("nondeterministic hash at seg %d layer %d", idx, i)
			}
		}
	}
	// Sanity: hash must match a direct SHA-256 of the same body.
	body := make([]byte, 32)
	for j := range body {
		body[j] = 7 // payload 7 + index 0
	}
	want := sha256.Sum256(body)
	if first[0][0] != hexEncode(want) {
		t.Fatalf("segment 0 hash mismatch")
	}
}

func hexEncode(sum [32]byte) string {
	const hexd = "0123456789abcdef"
	out := make([]byte, 64)
	for i, b := range sum {
		out[i*2] = hexd[b>>4]
		out[i*2+1] = hexd[b&0x0f]
	}
	return string(out)
}
