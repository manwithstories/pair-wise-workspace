package manifest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"relayforge/internal/timebase"
)

func writeBundle(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		abs := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const mediaPlaylist = `#EXTM3U
#EXT-X-VERSION:3
#EXT-X-TARGETDURATION:7
#EXT-X-MEDIA-SEQUENCE:0
#EXTINF:6.006,
seg0.ts
#EXTINF:6.006,
seg1.ts
#EXTINF:3.003,
seg2.ts
#EXT-X-ENDLIST
`

const masterPlaylist = `#EXTM3U
#EXT-X-VERSION:3
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="aud",NAME="main",LANGUAGE="en",URI="audio/en.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=640x360,CODECS="avc1.4d401e,mp4a.40.2",AUDIO="aud"
video/360p.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=2400000,RESOLUTION=1280x720,CODECS="avc1.4d401f,mp4a.40.2",AUDIO="aud"
video/720p.m3u8
`

func TestParseHLSMediaExactDurations(t *testing.T) {
	root := writeBundle(t, map[string]string{"v/index.m3u8": mediaPlaylist})
	res, err := ParseHLSFile(root, "v/index.m3u8", HLSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Master {
		t.Fatal("media playlist reported as master")
	}
	rend := res.Renditions[0]
	if len(rend.Segments) != 3 {
		t.Fatalf("got %d segments, want 3", len(rend.Segments))
	}
	if got := rend.Segments[0].Duration; got != 6006*timebase.Duration(timebase.NanosPerMilli) {
		t.Errorf("segment 0 duration = %d, want 6006000000", got)
	}
	wantStart := 6006 * timebase.Duration(timebase.NanosPerMilli)
	if got := rend.Segments[1].Start; got != timebase.Instant(wantStart) {
		t.Errorf("segment 1 start = %d, want %d", got, wantStart)
	}
	if got := rend.Segments[2].Start; got != timebase.Instant(2*wantStart) {
		t.Errorf("segment 2 start = %d, want %d", got, 2*wantStart)
	}
	if got := rend.Segments[0].URI; got != "v/seg0.ts" {
		t.Errorf("segment URI = %q, want v/seg0.ts", got)
	}
	if got := rend.Segments[2].URI; got != "v/seg2.ts" {
		t.Errorf("segment URI = %q", got)
	}
}

func TestParseHLSMaster(t *testing.T) {
	root := writeBundle(t, map[string]string{
		"index.m3u8":      masterPlaylist,
		"video/360p.m3u8": mediaPlaylist,
		"video/720p.m3u8": mediaPlaylist,
		"audio/en.m3u8":   mediaPlaylist,
	})
	res, err := ParseHLSFile(root, "index.m3u8", HLSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Master {
		t.Fatal("master playlist not detected")
	}
	if len(res.Renditions) != 3 {
		t.Fatalf("got %d renditions, want 3", len(res.Renditions))
	}
	tracks := map[string]int{}
	for _, r := range res.Renditions {
		tracks[r.Track]++
		if r.Source == "" {
			t.Errorf("rendition %s has empty Source", r.ID)
		}
	}
	if tracks[TrackVideo] != 2 || tracks[TrackAudio] != 1 {
		t.Errorf("track counts = %v, want 2 video 1 audio", tracks)
	}
	if res.Renditions[0].Bandwidth != 800000 {
		t.Errorf("bandwidth = %d, want 800000", res.Renditions[0].Bandwidth)
	}
}

func TestTruncatedPlaylistRejected(t *testing.T) {
	// A URI line with no preceding EXTINF means the manifest was cut
	// mid-segment. Reporting a short timeline as complete would hide media.
	truncated := `#EXTM3U
#EXT-X-VERSION:3
#EXT-X-TARGETDURATION:7
#EXTINF:6.006,
seg0.ts
#EXTINF:6.006,
seg1.ts
seg2.ts
#EXT-X-ENDLIST
`
	root := writeBundle(t, map[string]string{"v/index.m3u8": truncated})
	_, err := ParseHLSFile(root, "v/index.m3u8", HLSOptions{})
	if err == nil {
		t.Fatal("truncated playlist accepted")
	}
	var f *timebase.Fault
	if !errors.As(err, &f) || f.Code != "hls-truncated" {
		t.Fatalf("error = %v, want hls-truncated", err)
	}
	if f.Segment != 2 {
		t.Errorf("fault segment = %d, want 2 (the dangling URI's ordinal)", f.Segment)
	}
}

func TestDanglingEXTINFRejected(t *testing.T) {
	// The mirror case: an EXTINF with no following URI.
	truncated := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:7\n#EXTINF:6.006,\nseg0.ts\n#EXTINF:6.006,\n"
	root := writeBundle(t, map[string]string{"v/index.m3u8": truncated})
	_, err := ParseHLSFile(root, "v/index.m3u8", HLSOptions{})
	if err == nil || !strings.Contains(err.Error(), "hls-truncated") {
		t.Fatalf("dangling EXTINF error = %v, want hls-truncated", err)
	}
}

func TestDuplicateHLSReferenceQuarantined(t *testing.T) {
	dup := `#EXTM3U
#EXT-X-VERSION:3
#EXT-X-TARGETDURATION:7
#EXTINF:6.006,
seg0.ts
#EXTINF:6.006,
seg0.ts
#EXTINF:6.006,
seg2.ts
#EXT-X-ENDLIST
`
	root := writeBundle(t, map[string]string{"v/index.m3u8": dup})
	res, err := ParseHLSFile(root, "v/index.m3u8", HLSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	segs := res.Renditions[0].Segments
	if len(segs) != 3 {
		t.Fatalf("got %d segments, want 3 (duplicate keeps its slot)", len(segs))
	}
	if !segs[1].Missing {
		t.Error("duplicate segment was not marked Missing")
	}
	if segs[1].Start != segs[0].End() {
		t.Error("duplicate slot start was rewritten; timeline must not compress")
	}
	if segs[2].Start != timebase.Instant(2*6006*timebase.Duration(timebase.NanosPerMilli)) {
		t.Errorf("later slot start = %d, want unchanged 12012ms", segs[2].Start)
	}
	if len(res.Warnings) != 1 || res.Warnings[0].Code != "hls-seq-duplicate" {
		t.Fatalf("warnings = %v, want one hls-seq-duplicate", res.Warnings)
	}
	if res.Warnings[0].Segment != 1 {
		t.Errorf("warning segment = %d, want 1", res.Warnings[0].Segment)
	}
}

func TestHLSRejectsEscapingURIs(t *testing.T) {
	bad := strings.Replace(mediaPlaylist, "seg1.ts", "../../etc/passwd", 1)
	root := writeBundle(t, map[string]string{"v/index.m3u8": bad})
	_, err := ParseHLSFile(root, "v/index.m3u8", HLSOptions{})
	if err == nil {
		t.Fatal("path escape accepted")
	}
	var f *timebase.Fault
	if !timebase.IsFault(err) || !strings.Contains(err.Error(), "path-escape") {
		t.Fatalf("expected path-escape fault, got %v (%T)", err, f)
	}
}

func TestHLSRejectsAbsoluteChildPath(t *testing.T) {
	master := strings.Replace(masterPlaylist, `URI="audio/en.m3u8"`, `URI="/etc/passwd"`, 1)
	root := writeBundle(t, map[string]string{
		"index.m3u8":      master,
		"video/360p.m3u8": mediaPlaylist,
		"video/720p.m3u8": mediaPlaylist,
	})
	_, err := ParseHLSFile(root, "index.m3u8", HLSOptions{})
	if err == nil {
		t.Fatal("absolute child path accepted")
	}
	if !strings.Contains(err.Error(), "path-escape") {
		t.Fatalf("expected path-escape fault, got %v", err)
	}
}

const dashTimeline = `<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" mediaPresentationDuration="PT12S">
  <Period id="p0">
    <AdaptationSet id="1" contentType="video" mimeType="video/mp4" codecs="avc1.4d401f">
      <SegmentTemplate timescale="90000" media="v/$RepresentationID$/seg-$Number$.m4s" initialization="v/$RepresentationID$/init.mp4">
        <SegmentTimeline>
          <S t="0" d="540540" r="1"/>
          <S d="270270"/>
        </SegmentTimeline>
      </SegmentTemplate>
      <Representation id="720p" bandwidth="2400000"/>
    </AdaptationSet>
  </Period>
</MPD>
`

func TestParseDASHTimeline(t *testing.T) {
	root := writeBundle(t, map[string]string{"dash/manifest.mpd": dashTimeline})
	rends, warnings, err := ParseDASHFile(root, "dash/manifest.mpd", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(rends) != 1 {
		t.Fatalf("got %d renditions, want 1", len(rends))
	}
	r := rends[0]
	if r.ID != "720p" || r.Track != TrackVideo {
		t.Fatalf("rendition = %+v", r)
	}
	if len(r.Segments) != 3 {
		t.Fatalf("got %d segments, want 3", len(r.Segments))
	}
	// 540540/90000 s = 6.006 s exactly.
	if got := r.Segments[0].Duration; got != 6006*timebase.Duration(timebase.NanosPerMilli) {
		t.Errorf("duration = %d, want 6006ms", got)
	}
	if got := r.Segments[2].Start; got != timebase.Instant(2*6006*timebase.Duration(timebase.NanosPerMilli)) {
		t.Errorf("third start = %d, want 12012ms", got)
	}
	if got := r.Segments[0].URI; got != "dash/v/720p/seg-1.m4s" {
		t.Errorf("segment URI = %q", got)
	}
	if got := r.Segments[1].URI; got != "dash/v/720p/seg-2.m4s" {
		t.Errorf("segment URI = %q", got)
	}
}

func TestDASHRejectsZeroTimescale(t *testing.T) {
	mpd := strings.Replace(dashTimeline, `timescale="90000"`, `timescale="0"`, 1)
	root := writeBundle(t, map[string]string{"m.mpd": mpd})
	_, _, err := ParseDASHFile(root, "m.mpd", DefaultLimits())
	if err == nil {
		t.Fatal("zero timescale accepted")
	}
	if !strings.Contains(err.Error(), "dash-timescale-invalid") {
		t.Fatalf("expected timescale fault, got %v", err)
	}
}

func TestDASHRejectsInvalidDuration(t *testing.T) {
	mpd := strings.Replace(dashTimeline, `d="270270"`, `d="0"`, 1)
	root := writeBundle(t, map[string]string{"m.mpd": mpd})
	_, _, err := ParseDASHFile(root, "m.mpd", DefaultLimits())
	if err == nil {
		t.Fatal("zero segment duration accepted")
	}
	if !strings.Contains(err.Error(), "dash-duration-invalid") {
		t.Fatalf("expected duration fault, got %v", err)
	}
}

func TestDASHTemplatePadding(t *testing.T) {
	got, err := applyMediaTemplate("a/$RepresentationID$/seg-$Number%05d$.m4s", "v0", 42, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != "a/v0/seg-00042.m4s" {
		t.Fatalf("template = %q", got)
	}
	if _, err := applyMediaTemplate("$Nope$/x.m4s", "v0", 1, 0, 0); err == nil {
		t.Fatal("unknown template variable accepted")
	}
	if _, err := applyMediaTemplate("$Number%0d$.m4s", "v0", 1, 0, 0); err == nil {
		t.Fatal("invalid width accepted")
	}
}

func TestDASHDuplicateRepresentationQuarantined(t *testing.T) {
	mpd := `<?xml version="1.0"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" mediaPresentationDuration="PT6S">
  <Period>
    <AdaptationSet contentType="video" mimeType="video/mp4">
      <SegmentTemplate timescale="0" media="x-$Number$.m4s"/>
      <Representation id="v0"/>
      <Representation id="v1"/>
    </AdaptationSet>
  </Period>
</MPD>`
	root := writeBundle(t, map[string]string{"m.mpd": mpd})
	_, warnings, err := ParseDASHFile(root, "m.mpd", DefaultLimits())
	if err == nil {
		t.Fatal("no usable representation but no error")
	}
	if len(warnings) != 2 {
		t.Fatalf("got %d warnings, want one per broken representation: %v", len(warnings), warnings)
	}
	if warnings[0].Code != "dash-timescale-invalid" {
		t.Errorf("warning code = %q", warnings[0].Code)
	}
}

func TestDASHMultiPeriodRejected(t *testing.T) {
	mpd := `<?xml version="1.0"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011"><Period/><Period/></MPD>`
	root := writeBundle(t, map[string]string{"m.mpd": mpd})
	_, _, err := ParseDASHFile(root, "m.mpd", DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "dash-multi-period") {
		t.Fatalf("multi-period MPD not rejected: %v", err)
	}
}

func TestHLSEnforcesSegmentLimit(t *testing.T) {
	many := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:1\n"
	for i := 0; i < 6; i++ {
		many += "#EXTINF:1.0,\nseg" + string(rune('0'+i)) + ".ts\n"
	}
	many += "#EXT-X-ENDLIST\n"
	root := writeBundle(t, map[string]string{"v.m3u8": many})
	_, err := ParseHLSFile(root, "v.m3u8", HLSOptions{Limits: Limits{Segments: 4}})
	if err == nil || !strings.Contains(err.Error(), "hls-segments-limit") {
		t.Fatalf("segment limit not enforced: %v", err)
	}
}
