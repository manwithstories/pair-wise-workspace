package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/clearliu/archivectl/clock"
	"github.com/clearliu/archivectl/pipeline"
)

func testBundle(t *testing.T, nSeg int) *Bundle {
	t.Helper()
	rends := pipeline.DefaultRenditions()
	layers := map[string][]*pipeline.LayerSegment{}
	for _, r := range rends {
		var segs []*pipeline.LayerSegment
		for i := 0; i < nSeg; i++ {
			body := []byte(r.Name + "-segment-" + padIndex(i))
			h := sha256.Sum256(body)
			segs = append(segs, &pipeline.LayerSegment{
				Rendition: r.Name, Index: i,
				Start:    clock.Nanosecond(int64(i) * clock.NanosecondsPerSecond),
				Duration: clock.Nanosecond(clock.NanosecondsPerSecond),
				Bytes:    body, Hash: h,
			})
		}
		layers[r.Name] = segs
	}
	return FromReport(layers, rends, 1)
}

func TestRenderAndVerify(t *testing.T) {
	b := testBundle(t, 6)
	master, media, err := b.Render()
	if err != nil {
		t.Fatal(err)
	}
	if len(media) != 3 {
		t.Fatalf("media playlists = %d, want 3", len(media))
	}
	if !strings.Contains(master.Content, "#EXTM3U") || !strings.Contains(master.Content, "BANDWIDTH") {
		t.Fatalf("master playlist missing required tags:\n%s", master.Content)
	}
	v, err := Verify(master, media)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !v.AllVOD || !v.ConsistentSize {
		t.Fatalf("verification flags wrong: %+v", v)
	}
	for name, n := range v.SegmentsPer {
		if n != 6 {
			t.Fatalf("%s has %d segments, want 6", name, n)
		}
	}
}

func TestSegmentURIsOrderedAndZeroPadded(t *testing.T) {
	b := testBundle(t, 11)
	_, media, err := b.Render()
	if err != nil {
		t.Fatal(err)
	}
	var low string
	for _, mp := range media {
		if mp.Filename == "low.m3u8" {
			low = mp.Content
		}
	}
	if !strings.Contains(low, "low/seg-00000.ts") || !strings.Contains(low, "low/seg-00010.ts") {
		t.Fatalf("missing zero-padded ordered URIs:\n%s", low)
	}
	// EXTINF durations must be present and ~1 second.
	if !strings.Contains(low, "#EXTINF:1.000") && !strings.Contains(low, "#EXTINF:1") {
		t.Fatalf("missing EXTINF duration:\n%s", low)
	}
	if !strings.Contains(low, "#EXT-X-ENDLIST") {
		t.Fatal("media playlist not closed with ENDLIST")
	}
}

func TestManifestHashDeterministic(t *testing.T) {
	hash := func() string {
		b := testBundle(t, 6)
		master, media, err := b.Render()
		if err != nil {
			t.Fatal(err)
		}
		sum := ManifestSHA256(master, media)
		return hex.EncodeToString(sum[:])
	}
	h1, h2 := hash(), hash()
	if h1 != h2 {
		t.Fatalf("manifest hash not deterministic: %s vs %s", h1, h2)
	}
	if len(h1) != 64 {
		t.Fatalf("hash length = %d", len(h1))
	}
}

func TestVariantOrderingByBandwidth(t *testing.T) {
	b := testBundle(t, 3)
	master, _, err := b.Render()
	if err != nil {
		t.Fatal(err)
	}
	low := strings.Index(master.Content, "low.m3u8")
	mid := strings.Index(master.Content, "mid.m3u8")
	high := strings.Index(master.Content, "high.m3u8")
	if low < 0 || mid < 0 || high < 0 || !(low < mid && mid < high) {
		t.Fatalf("variants not bandwidth-ordered:\n%s", master.Content)
	}
}

func TestVerifyRejectsInconsistentSegmentCount(t *testing.T) {
	b := testBundle(t, 6)
	master, media, err := b.Render()
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt one media playlist by truncating its segment lines.
	for _, mp := range media {
		if mp.Filename == "high.m3u8" {
			lines := strings.Split(mp.Content, "\n")
			var kept []string
			dropped := 0
			for _, ln := range lines {
				if strings.HasPrefix(ln, "high/seg-") && dropped < 2 {
					dropped++
					continue
				}
				kept = append(kept, ln)
			}
			mp.Content = strings.Join(kept, "\n")
		}
	}
	if _, err := Verify(master, media); clock.AsFault(err) == nil {
		t.Fatal("expected verification failure on inconsistent counts")
	}
}
