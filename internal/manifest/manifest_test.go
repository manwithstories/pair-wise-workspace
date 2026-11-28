package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"relaycheck/internal/clock"
)

func testSegments(n int) []Segment {
	segs := make([]Segment, n)
	for i := range segs {
		segs[i] = Segment{
			URI:      "v0/seg_" + strings.Repeat("0", 3-len(itoa(i))) + itoa(i) + ".ts",
			Duration: clock.R(2002, 1000),
		}
	}
	segs[2].Discontinuity = true
	return segs
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

func testVariants() []Variant {
	mk := func(name string, bw uint32) Variant {
		segs := testSegments(3)
		for i := range segs {
			segs[i].URI = name + "/" + strings.TrimPrefix(segs[i].URI, "v0/")
		}
		return Variant{Name: name, Bandwidth: bw, Resolution: "1280x720", FrameRate: 29.97, Segments: segs}
	}
	return []Variant{mk("v0", 800000), mk("v1", 1500000), mk("v2", 3000000)}
}

func TestBuildAndRoundtrip(t *testing.T) {
	dir := t.TempDir()
	subs := SubsGroup{
		GroupID: "subs", Name: "English", Language: "en", URI: "subs.m3u8",
		Segments: []Segment{
			{URI: "subs/seg_000.vtt", Duration: clock.R(2, 1)},
			{URI: "subs/seg_001.vtt", Duration: clock.R(2, 1), Gap: true},
		},
	}
	b, err := BuildAll(dir, testVariants(), subs)
	if err != nil {
		t.Fatalf("BuildAll: %v", err)
	}
	ok, total, errs := b.Roundtrip()
	if ok != total || len(errs) != 0 {
		t.Fatalf("roundtrip %d/%d errs=%v", ok, total, errs)
	}
	if total != 5 {
		t.Fatalf("total = %d, want 5", total)
	}
	// Master must reference variants and the subtitle group exactly once.
	data, err := os.ReadFile(filepath.Join(dir, "master.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	for _, want := range []string{"v0.m3u8", "v1.m3u8", "v2.m3u8", "EXT-X-MEDIA", "subs.m3u8", "SUBTITLES=\"subs\""} {
		if !strings.Contains(s, want) {
			t.Errorf("master missing %q:\n%s", want, s)
		}
	}
	if strings.Count(s, "EXT-X-MEDIA") != 1 {
		t.Errorf("EXT-X-MEDIA count = %d, want 1", strings.Count(s, "EXT-X-MEDIA"))
	}
	// Discontinuity and GAP flags must survive the round trip.
	v0, err := os.ReadFile(filepath.Join(dir, "v0.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(v0), "#EXT-X-DISCONTINUITY\n") {
		t.Errorf("v0 playlist missing discontinuity:\n%s", v0)
	}
	sub, err := os.ReadFile(filepath.Join(dir, "subs.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sub), "#EXT-X-GAP") {
		t.Errorf("subs playlist missing gap:\n%s", sub)
	}
}

func TestSafeURI(t *testing.T) {
	good := []string{"seg_0.ts", "v0/seg_1.ts", "subs/a.vtt"}
	bad := []string{"", "/etc/passwd", "../x.ts", "a/../../b", "http://evil/x",
		"a\\b", "//double", "a//b", "v0/../v1/x"}
	for _, u := range good {
		if !SafeURI(u) {
			t.Errorf("SafeURI(%q) = false, want true", u)
		}
	}
	for _, u := range bad {
		if SafeURI(u) {
			t.Errorf("SafeURI(%q) = true, want false", u)
		}
	}
}

func TestUnsafeURIRejected(t *testing.T) {
	dir := t.TempDir()
	v := testVariants()
	v[0].Segments[0].URI = "../escape.ts"
	_, err := BuildAll(dir, v, SubsGroup{GroupID: "subs", URI: "subs.m3u8",
		Segments: []Segment{{URI: "subs/s.vtt", Duration: clock.R(2, 1)}}})
	if err == nil {
		t.Fatal("expected error for unsafe segment URI")
	}
}
