package catalog

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"relayforge/internal/align"
	"relayforge/internal/manifest"
	"relayforge/internal/timebase"
)

const ms = timebase.Duration(timebase.NanosPerMilli)

func seg(n int64, startMs, durMs int64, uri string) manifest.Segment {
	return manifest.Segment{
		Number:   n,
		Start:    timebase.Instant(startMs * int64(ms)),
		Duration: timebase.Duration(durMs) * ms,
		URI:      uri,
	}
}

func alignedResult(t *testing.T) *align.Result {
	t.Helper()
	slots := []manifest.Segment{seg(0, 0, 2000, "v/seg0.ts"), seg(1, 2000, 2000, "v/seg1.ts"), seg(2, 4000, 2000, "v/seg2.ts")}
	short := []manifest.Segment{seg(0, 0, 2000, "v/seg0.ts"), seg(2, 4000, 2000, "v/seg2.ts")}
	res, err := align.Match([]manifest.Rendition{
		{ID: "1080p", Track: manifest.TrackVideo, Bandwidth: 4_000_000, Segments: slots},
		{ID: "720p", Track: manifest.TrackVideo, Bandwidth: 2_000_000, Segments: short},
		{ID: "aac", Track: manifest.TrackAudio, Segments: slots},
	}, align.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestWriteProducesPlaylistsAndIndex(t *testing.T) {
	res := alignedResult(t)
	root := t.TempDir()
	b, err := Write(res, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Files) != 5 {
		t.Fatalf("files = %v, want master, index and three media playlists", b.Files)
	}
	for _, want := range []string{"master.m3u8", "index/slots.tsv", "media/1080p.m3u8", "media/720p.m3u8", "media/aac.m3u8"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(want))); err != nil {
			t.Errorf("missing %s: %v", want, err)
		}
	}
	body, err := os.ReadFile(filepath.Join(root, "media/720p.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, "#EXT-X-GAP") {
		t.Errorf("720p playlist lost the gap marker:\n%s", text)
	}
	if !strings.Contains(text, "#EXT-X-ENDLIST") {
		t.Errorf("720p playlist is not closed:\n%s", text)
	}
	// The gap slot must sit between seg0 and seg2, not be dropped.
	i0 := strings.Index(text, "v/seg0.ts")
	iGap := strings.Index(text, "#EXT-X-GAP")
	i2 := strings.Index(text, "v/seg2.ts")
	if !(i0 >= 0 && iGap > i0 && i2 > iGap) {
		t.Errorf("gap not preserved between segments:\n%s", text)
	}
	// Duration 2.000 must be written exactly.
	if !strings.Contains(text, "#EXTINF:2.000000000,") {
		t.Errorf("exact EXTINF missing:\n%s", text)
	}
}

func TestWriteIsDeterministic(t *testing.T) {
	res := alignedResult(t)
	rootA, rootB := t.TempDir(), t.TempDir()
	a, err := Write(res, Options{Root: rootA})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Write(res, Options{Root: rootB})
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest != b.Digest {
		t.Fatalf("digests differ: %s != %s", a.Digest, b.Digest)
	}
	for _, rel := range a.Files {
		ha, err := HashFile(filepath.Join(rootA, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		hb, err := HashFile(filepath.Join(rootB, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if ha != hb {
			t.Errorf("%s differs between runs", rel)
		}
	}
}

func TestSlotIndexRecordsGaps(t *testing.T) {
	res := alignedResult(t)
	root := t.TempDir()
	if _, err := Write(res, Options{Root: root}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "index/slots.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1+3*3 {
		t.Fatalf("slot index has %d lines, want header + 9: %v", len(lines), lines)
	}
	found := false
	for _, line := range lines {
		if strings.Contains(line, "\t720p\tvideo\t-\t-\t-\tgap") {
			found = true
			fields := strings.Split(line, "\t")
			if fields[0] != "1" {
				t.Errorf("gap row slot = %s, want 1", fields[0])
			}
			if fields[1] != "2000000000" {
				t.Errorf("gap row start = %s, want 2000000000 (not compressed)", fields[1])
			}
		}
	}
	if !found {
		t.Fatalf("missing gap row:\n%s", data)
	}
}

func TestWriteRejectsMissingRoot(t *testing.T) {
	if _, err := Write(alignedResult(t), Options{}); err == nil {
		t.Fatal("empty root accepted")
	}
}

func TestMasterPlaylistReferencesMediaFiles(t *testing.T) {
	res := alignedResult(t)
	root := t.TempDir()
	if _, err := Write(res, Options{Root: root}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "master.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"media/1080p.m3u8", "media/720p.m3u8", "TYPE=AUDIO"} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("master missing %q:\n%s", want, data)
		}
	}
}

func TestCountSegmentsMatchesTimeline(t *testing.T) {
	res := alignedResult(t)
	got, gaps := CountSegments(res)
	if got != 8 || gaps != 1 {
		t.Errorf("CountSegments = %d segments, %d gaps; want 8 and 1", got, gaps)
	}
}
