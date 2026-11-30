package manifest

import (
	"os"
	"path/filepath"
	"testing"

	"pairflow/internal/model"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParseHLSMediaPlaylist(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "seg0.ts"), "fake-ts")
	writeFile(t, filepath.Join(dir, "seg1.ts"), "fake-ts")
	playlist := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n" +
		"#EXT-X-MEDIA-SEQUENCE:10\n#EXTINF:4.0,\nseg0.ts\n#EXTINF:4.0,\nseg1.ts\n" +
		"#EXT-X-ENDLIST\n"
	playlistPath := filepath.Join(dir, "index.m3u8")
	writeFile(t, playlistPath, playlist)

	m, issues, err := ParseHLS(playlistPath)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != "hls" || len(m.Segments) != 2 {
		t.Fatalf("manifest kind=%s segments=%d", m.Kind, len(m.Segments))
	}
	if m.Segments[0].Sequence != 10 || m.Segments[1].Sequence != 11 {
		t.Fatalf("sequences = %d,%d want 10,11", m.Segments[0].Sequence, m.Segments[1].Sequence)
	}
	if !m.Segments[0].Exists || !m.Segments[1].Exists {
		t.Fatal("both segments should exist")
	}
	if len(issues) != 0 {
		t.Fatalf("unexpected issues: %+v", issues)
	}
}

func TestParseHLSMissingAndEscape(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "present.ts"), "fake-ts")
	playlist := "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\npresent.ts\n" +
		"#EXTINF:4.0,\ngone.ts\n#EXTINF:4.0,\n../../etc/evil.ts\n#EXT-X-ENDLIST\n"
	playlistPath := filepath.Join(dir, "index.m3u8")
	writeFile(t, playlistPath, playlist)

	m, issues, err := ParseHLS(playlistPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Segments) != 3 {
		t.Fatalf("segments = %d, want 3", len(m.Segments))
	}
	classes := map[model.IssueClass]int{}
	for _, is := range issues {
		classes[is.Class]++
	}
	if classes[model.IssueMissingSegment] != 1 {
		t.Fatalf("missing issues = %d, want 1", classes[model.IssueMissingSegment])
	}
	if classes[model.IssuePathEscape] != 1 {
		t.Fatalf("path escape issues = %d, want 1", classes[model.IssuePathEscape])
	}
}

func TestParseHLSMaster(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "v0.ts"), "fake-ts")
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=500000\nmedia/index.m3u8\n"
	writeFile(t, filepath.Join(dir, "master.m3u8"), master)
	media := "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\n../v0.ts\n#EXT-X-ENDLIST\n"
	writeFile(t, filepath.Join(dir, "media", "index.m3u8"), media)

	m, _, err := ParseHLS(filepath.Join(dir, "master.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Segments) != 1 || !m.Segments[0].Exists {
		t.Fatalf("flattened segments = %+v", m.Segments)
	}
}

func TestParseDASHTemplate(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "init.mp4"), "init")
	writeFile(t, filepath.Join(dir, "chunk-1.m4s"), "a")
	writeFile(t, filepath.Join(dir, "chunk-2.m4s"), "b")
	mpd := `<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011">
  <Period>
    <AdaptationSet contentType="video">
      <Representation id="v0" bandwidth="800000">
        <SegmentTemplate timescale="90000" initialization="init.mp4" media="chunk-$Number$.m4s" startNumber="1">
          <SegmentTimeline>
            <S t="0" d="360000" r="1"/>
          </SegmentTimeline>
        </SegmentTemplate>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`
	mpdPath := filepath.Join(dir, "manifest.mpd")
	writeFile(t, mpdPath, mpd)

	m, issues, err := ParseDASH(mpdPath)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != "dash" || len(m.Segments) != 2 {
		t.Fatalf("kind=%s segments=%d", m.Kind, len(m.Segments))
	}
	if m.Segments[0].URI != "chunk-1.m4s" || m.Segments[1].URI != "chunk-2.m4s" {
		t.Fatalf("URIs = %s, %s", m.Segments[0].URI, m.Segments[1].URI)
	}
	if m.Segments[0].InitPath == "" || !filepath.IsAbs(m.Segments[0].InitPath) {
		t.Fatalf("init path not resolved: %q", m.Segments[0].InitPath)
	}
	if len(issues) != 0 {
		t.Fatalf("unexpected issues: %+v", issues)
	}
}

func TestResolveRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "secret.ts")
	writeFile(t, target, "secret")
	link := filepath.Join(root, "link.ts")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := Resolve(root, filepath.Join(root, "index.m3u8"), "link.ts"); err != ErrPathEscape {
		t.Fatalf("err = %v, want ErrPathEscape", err)
	}
}
