package main

import (
	"path/filepath"
	"testing"

	"archivecheck/internal/adapter"
	"archivecheck/internal/adapter/sequence"
	"archivecheck/internal/timeline"
)

// TestLayerIsolationKeepsSampleWhenOneTrackFails verifies the design choice
// behind the acceptance count: a quarantined layer never blanks the whole
// sample if another track still covers that instant.
func TestLayerIsolationKeepsSampleWhenOneTrackFails(t *testing.T) {
	dir := t.TempDir()
	cfg := demoConfig{Seed: 2, Tracks: 4, Frames: 40, SampleRate: 24, FaultSet: "all"}
	sd := newSeeder(cfg, dir)
	paths, _, err := sd.writeAll()
	if err != nil {
		t.Fatal(err)
	}
	reg := adapter.NewRegistry()
	_ = sequence.Register(reg)
	var ms []adapter.Manifest
	for _, p := range paths {
		m, err := sequence.OpenManifest(dir, p, reg)
		if err != nil {
			t.Fatal(err)
		}
		ms = append(ms, m)
	}
	specs := make([]timeline.LayerSpec, len(ms))
	for i := range ms {
		specs[i] = timeline.LayerSpec{Name: ms[i].Track, Layer: i, Opacity: 0.5}
	}
	plan, err := timeline.Build(specs, ms, 24)
	if err != nil {
		t.Fatal(err)
	}
	rn := newRunner(cfg, &discard{}, plan, filepath.Join(dir, "src"))
	// The corrupted frames (at plan indices 4 and 10) become gaps only on the
	// base layer; the upper layers cover them so the sample is still archived.
	for _, idx := range []int{4, 10} {
		src := ms[0].Frames[idx]
		img, layers, err := rn.composeAt(src.TimestampNs)
		if err != nil {
			t.Fatalf("sample %d: %v", idx, err)
		}
		if img == nil || len(layers) != 3 {
			t.Fatalf("sample %d layers=%v", idx, layers)
		}
	}
	if len(rn.notes) != 2 {
		t.Fatalf("expected 2 quarantine notes, got %d", len(rn.notes))
	}
	for _, n := range rn.notes {
		if n.Code == "" {
			t.Fatalf("empty quarantine code")
		}
	}
}
