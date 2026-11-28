package manifest

import (
	"strings"
	"testing"

	"github.com/Eyevinn/hls-m3u8/m3u8"

	"mediasync/internal/align"
)

func samplePlan() *align.Plan {
	return &align.Plan{
		Segments: []align.Segment{
			{Index: 0, StartTick: 0, EndTick: 90000},
			{Index: 1, StartTick: 90000, EndTick: 180000},
			{Index: 2, StartTick: 180000, EndTick: 270000},
		},
		MaxSkew: align.Skew{SegmentIndex: 0, MaxTicks: 0},
	}
}

func sampleRenditions() []RenditionConfig {
	return []RenditionConfig{
		{Name: "v1", Bandwidth: 400000, Codecs: "mp4a.40.2", Resolution: "640x360"},
		{Name: "v2", Bandwidth: 1200000, Codecs: "avc1.640028", Resolution: "1280x720"},
		{Name: "v3", Bandwidth: 4000000, Codecs: "avc1.640032", Resolution: "1920x1080"},
	}
}

func TestBuildStructure(t *testing.T) {
	b, err := Build(samplePlan(), sampleRenditions())
	if err != nil {
		t.Fatal(err)
	}
	master := b.Media["master.m3u8"]
	if !strings.HasPrefix(master, "#EXTM3U") {
		t.Fatal("master must start with EXTM3U")
	}
	if strings.Count(master, "EXT-X-STREAM-INF") != 3 {
		t.Fatalf("master variants: %s", master)
	}
	for _, rc := range sampleRenditions() {
		text := b.Media[rc.Name+".m3u8"]
		if !strings.Contains(text, "EXT-X-PLAYLIST-TYPE:VOD") {
			t.Fatalf("%s missing VOD type", rc.Name)
		}
		if !strings.Contains(text, "EXT-X-ENDLIST") {
			t.Fatalf("%s missing ENDLIST", rc.Name)
		}
		if strings.Count(text, "#EXTINF") != 3 {
			t.Fatalf("%s segment count", rc.Name)
		}
		if !strings.Contains(text, rc.Name+"/seg-00000.m4s") {
			t.Fatalf("%s missing segment uri", rc.Name)
		}
	}
	names := b.FileNames()
	if len(names) != 4 || names[0] != "master.m3u8" {
		t.Fatalf("file names %v", names)
	}
}

func TestBuildDeterministic(t *testing.T) {
	b1, err := Build(samplePlan(), sampleRenditions())
	if err != nil {
		t.Fatal(err)
	}
	b2, err := Build(samplePlan(), sampleRenditions())
	if err != nil {
		t.Fatal(err)
	}
	d1, d2 := BundleDigest(b1), BundleDigest(b2)
	if d1 != d2 {
		t.Fatal("identical inputs must yield identical digests")
	}
	if len(d1) != 64 {
		t.Fatalf("digest length %d", len(d1))
	}
	// Reordering renditions must not silently change content: the digest is
	// order-sensitive by design (file names differ), but a rebuilt bundle
	// with the same order is byte-identical.
	if b1.Media["v1.m3u8"] != b2.Media["v1.m3u8"] {
		t.Fatal("media playlist not byte-stable across builds")
	}
}

func TestBuildUsesExactTickDurations(t *testing.T) {
	plan := &align.Plan{Segments: []align.Segment{
		{Index: 0, StartTick: 0, EndTick: 45000}, // 0.5 s
	}}
	b, err := Build(plan, sampleRenditions()[:1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.Media["v1.m3u8"], "#EXTINF:0.500,") {
		t.Fatalf("expected exact 0.500 EXTINF: %s", b.Media["v1.m3u8"])
	}
}

func TestBuildRejectsEmpty(t *testing.T) {
	if _, err := Build(nil, sampleRenditions()); err == nil {
		t.Fatal("nil plan must fail")
	}
	if _, err := Build(samplePlan(), nil); err == nil {
		t.Fatal("no renditions must fail")
	}
}

func TestRoundTripsThroughDecoder(t *testing.T) {
	b, err := Build(samplePlan(), sampleRenditions())
	if err != nil {
		t.Fatal(err)
	}
	p, listType, err := m3u8.DecodeFrom(strings.NewReader(b.Media["master.m3u8"]), true)
	if err != nil {
		t.Fatal(err)
	}
	if listType != m3u8.MASTER {
		t.Fatalf("list type %v", listType)
	}
	mp := p.(*m3u8.MasterPlaylist)
	if len(mp.Variants) != 3 {
		t.Fatalf("decoded variants %d", len(mp.Variants))
	}
}

func TestSHA256Format(t *testing.T) {
	got := SHA256("abc")
	if len(got) != 64 || got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("sha256 mismatch: %s", got)
	}
}
