package main

import (
	"testing"

	"archivecheck/internal/adapter"
	"archivecheck/internal/adapter/sequence"
	"archivecheck/internal/media"
	"archivecheck/internal/timeline"
)

func TestSeedManifestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := demoConfig{Seed: 1, Tracks: 4, Frames: 40, SampleRate: 24, FaultSet: "all"}
	sd := newSeeder(cfg, dir)
	paths, planted, err := sd.writeAll()
	if err != nil {
		t.Fatal(err)
	}
	if planted != 2 {
		t.Fatalf("planted=%d want 2", planted)
	}
	reg := adapter.NewRegistry()
	if err := sequence.Register(reg); err != nil {
		t.Fatal(err)
	}
	var ms []adapter.Manifest
	for _, p := range paths {
		m, err := sequence.OpenManifest(dir, p, reg)
		if err != nil {
			t.Fatalf("open %s: %v", p, err)
		}
		ms = append(ms, m)
	}
	specs := make([]timeline.LayerSpec, len(ms))
	for i := range ms {
		specs[i] = timeline.LayerSpec{Name: ms[i].Track, Layer: i, Opacity: 1}
	}
	plan, err := timeline.Build(specs, ms, 24)
	if err != nil {
		t.Fatal(err)
	}
	if plan.FrameTotal != cfg.Frames {
		t.Fatalf("frame total %d want %d", plan.FrameTotal, cfg.Frames)
	}
	// The shorter upper layers must expose gaps at the tail, not neighbour
	// copies.
	last := plan.Tracks[0]
	if plan.ClipAt(last, plan.EndNs-1) == nil {
		t.Fatal("base track should cover the final sample")
	}
	top := plan.Tracks[len(plan.Tracks)-1]
	if plan.ClipAt(top, plan.EndNs-1) != nil {
		t.Fatal("short upper track should be a gap at the tail")
	}
}

func TestProbesCatchBothFatalClasses(t *testing.T) {
	res, err := runFaultProbes(&discard{}, 24)
	if err != nil {
		t.Fatal(err)
	}
	if !res.codes[string(media.FaultTimebaseOverflow)] {
		t.Fatal("timebase overflow not caught")
	}
	if !res.codes[string(media.FaultDuplicateTimestamp)] {
		t.Fatal("duplicate timestamp not caught")
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
