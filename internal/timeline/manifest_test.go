package timeline

import (
	"strings"
	"testing"

	"archivecheck/internal/adapter"
	"archivecheck/internal/media"
)

func manifest(track string, n int, dims [2]int) adapter.Manifest {
	tb := media.Timebase{TicksPerSecond: 24}
	m := adapter.Manifest{Version: "sequence/v1", Track: track, Width: dims[0], Height: dims[1],
		Timebase: tb, Manifest: track + "/manifest.jsonl"}
	for i := 0; i < n; i++ {
		ns, _ := tb.TicksToNs(int64(i))
		m.Frames = append(m.Frames, media.FrameRef{
			Track: track, Sequence: i, TimestampNs: ns, Width: dims[0], Height: dims[1],
			SHA256: strings.Repeat("a", 64), Source: track + "/x.png",
		})
	}
	return m
}

func specs(n int) []LayerSpec {
	out := make([]LayerSpec, n)
	for i := 0; i < n; i++ {
		out[i] = LayerSpec{Name: string(rune('a' + i)), Layer: i, Opacity: 0.5 + 0.1*float64(i)}
	}
	return out
}

func TestValidateSpecs(t *testing.T) {
	if err := ValidateSpecs(specs(4)); err != nil {
		t.Fatal(err)
	}
	bad := []struct {
		name string
		in   []LayerSpec
		code media.FaultCode
	}{
		{"none", nil, media.FaultInvalidManifest},
		{"too many", specs(9), media.FaultInvalidManifest},
		{"dup name", []LayerSpec{{Name: "a", Layer: 0}, {Name: "a", Layer: 1}}, media.FaultInvalidManifest},
		{"dup layer", []LayerSpec{{Name: "a", Layer: 0}, {Name: "b", Layer: 0}}, media.FaultInvalidManifest},
		{"opacity", []LayerSpec{{Name: "a", Layer: 0, Opacity: 2}}, media.FaultInvalidManifest},
		{"empty", []LayerSpec{{Name: "", Layer: 0}}, media.FaultInvalidManifest},
	}
	for _, c := range bad {
		err := ValidateSpecs(c.in)
		f, ok := media.AsFault(err)
		if !ok || f.Code != c.code {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestBuildLayeredPlan(t *testing.T) {
	ms := []adapter.Manifest{
		manifest("a", 10, [2]int{32, 16}),
		manifest("b", 8, [2]int{32, 16}),
		manifest("c", 6, [2]int{32, 16}),
		manifest("d", 4, [2]int{32, 16}),
	}
	p, err := Build(specs(4), ms, 24)
	if err != nil {
		t.Fatal(err)
	}
	if p.FrameTotal != 10 || len(p.Tracks) != 4 || len(p.Manifests) != 4 {
		t.Fatalf("plan=%s", p)
	}
	if p.Tracks[0].Name != "a" || p.Tracks[3].Name != "d" {
		t.Fatalf("layer order %v", p.Tracks)
	}
	// Track d has 4 frames = 4/24 s; after that it is a gap, not frame 3.
	d := p.Tracks[3]
	last := d.Clips[0].OutNs
	if c := p.ClipAt(d, last); c != nil {
		t.Fatalf("expected gap after %d, got clip %+v", last, c)
	}
	if c := p.ClipAt(d, last-1); c == nil {
		t.Fatal("expected active clip just before out point")
	}
}

func TestBuildFaults(t *testing.T) {
	base := manifest("a", 3, [2]int{8, 8})
	cases := []struct {
		name string
		mut  func([]adapter.Manifest) ([]adapter.Manifest, []LayerSpec)
		code media.FaultCode
	}{
		{"count", func(m []adapter.Manifest) ([]adapter.Manifest, []LayerSpec) { return m, specs(2) }, media.FaultInvalidManifest},
		{"track mismatch", func(m []adapter.Manifest) ([]adapter.Manifest, []LayerSpec) {
			m[0].Track = "z"
			return m, specs(1)
		}, media.FaultInvalidManifest},
		{"dim mismatch", func(m []adapter.Manifest) ([]adapter.Manifest, []LayerSpec) {
			m = append(m, manifest("b", 3, [2]int{16, 8}))
			return m, specs(2)
		}, media.FaultDimensionMismatch},
		{"empty", func(m []adapter.Manifest) ([]adapter.Manifest, []LayerSpec) {
			m[0].Frames = nil
			return m, specs(1)
		}, media.FaultInvalidManifest},
		{"backwards", func(m []adapter.Manifest) ([]adapter.Manifest, []LayerSpec) {
			m[0].Frames[2].TimestampNs = m[0].Frames[0].TimestampNs
			return m, specs(1)
		}, media.FaultTimeRegression},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ms := []adapter.Manifest{manifest("a", 3, [2]int{8, 8})}
			sp := specs(1)
			ms, sp = c.mut(ms)
			_, err := Build(sp, ms, 24)
			f, ok := media.AsFault(err)
			if !ok || f.Code != c.code {
				t.Fatalf("want %s got %v", c.code, err)
			}
			if f.Stage != media.StageTimeline {
				t.Fatalf("stage=%s", f.Stage)
			}
		})
	}
	// bad sample rate
	if _, err := Build(specs(1), []adapter.Manifest{base}, 0); err == nil {
		t.Fatal("frame rate 0 accepted")
	}
}

func TestFrameAtDoesNotCopyNeighbour(t *testing.T) {
	m := manifest("a", 5, [2]int{8, 8})
	p, err := Build(specs(1), []adapter.Manifest{m}, 24)
	if err != nil {
		t.Fatal(err)
	}
	c := p.Tracks[0].Clips[0]
	// t maps to frame 3 (nearest earlier).
	tb := p.Timebase
	ns3 := m.Frames[3].TimestampNs
	fr, err := FrameAt(c, tb, ns3+1000)
	if err != nil || fr.Sequence != 3 {
		t.Fatalf("fr=%+v err=%v", fr, err)
	}
	if _, err := FrameAt(c, tb, c.InNs-1); err == nil {
		t.Fatal("time before clip must fail, not clamp")
	}
}
