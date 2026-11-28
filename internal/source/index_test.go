package source

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"metaaudit/internal/fault"

	"github.com/Eyevinn/hls-m3u8/m3u8"
)

// writeFixture creates a two-variant package: v0 has 3 segments, v1 has 3
// segments; when gap is true v1 skips sequence 1 and when dropFile is true
// v0's second segment file is absent.
func writeFixture(t *testing.T, root string, gap, dropFile bool) string {
	t.Helper()
	mustMk := func(p string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	touch := func(p string) {
		mustMk(p)
		if err := os.WriteFile(p, []byte("stub"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for vi := 0; vi < 2; vi++ {
		dir := filepath.Join(root, "v"+string(rune('0'+vi)))
		var b strings.Builder
		b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:0\n")
		// Four logical pages 0..3; in gap mode v1 page 1 is a GAP marker.
		for seq := 0; seq < 4; seq++ {
			if vi == 1 && gap && seq == 1 {
				b.WriteString("#EXTINF:2.0,\n#GAP:seg1.ts\n")
				continue
			}
			if vi == 1 && seq == 3 {
				b.WriteString("#EXT-X-DISCONTINUITY\n")
			}
			if vi == 0 && seq == 1 && dropFile {
				// Referenced but never written to disk.
				fmt.Fprintf(&b, "#EXTINF:2.0,\nseg%d.ts\n", seq)
				continue
			}
			fmt.Fprintf(&b, "#EXTINF:2.0,\nseg%d.ts\n", seq)
			touch(filepath.Join(dir, fmt.Sprintf("seg%d.ts", seq)))
		}
		b.WriteString("#EXT-X-ENDLIST\n")
		mustMk(filepath.Join(dir, "index.m3u8"))
		if err := os.WriteFile(filepath.Join(dir, "index.m3u8"),
			[]byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	master := m3u8.NewMasterPlaylist()
	ch0, _ := m3u8.NewMediaPlaylist(0, 8)
	ch1, _ := m3u8.NewMediaPlaylist(0, 8)
	master.Append("v0/index.m3u8", ch0, m3u8.VariantParams{Bandwidth: 500000})
	master.Append("v1/index.m3u8", ch1, m3u8.VariantParams{Bandwidth: 1000000})
	masterPath := filepath.Join(root, "master.m3u8")
	if err := os.WriteFile(masterPath, master.Encode().Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return masterPath
}

func TestLoadHappyPath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pkg")
	master := writeFixture(t, root, false, false)
	var fl fault.Log
	idx, err := Load(master, &fl)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Variants) != 2 {
		t.Fatalf("variants = %d", len(idx.Variants))
	}
	for _, v := range idx.Variants {
		if len(v.Segments) != 4 {
			t.Fatalf("%s segments = %d", v.ID, len(v.Segments))
		}
	}
	if fl.HasCode(fault.CodeIndexGap) {
		t.Fatal("unexpected gap fault")
	}
}

func TestLoadDetectsSequenceGapAndMissingFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pkg")
	master := writeFixture(t, root, true, true)
	var fl fault.Log
	idx, err := Load(master, &fl)
	if err != nil {
		t.Fatal(err)
	}
	// No silent renumbering: v1 keeps the gap placeholder then seq 2 and 3.
	v1 := idx.Variants[1]
	if !v1.Segments[1].Missing || v1.Segments[1].Seq != 1 {
		t.Fatalf("gap placeholder lost or renumbered: %+v", v1.Segments)
	}
	if v1.Segments[2].Seq != 2 || !v1.Segments[3].Discontinuity || v1.Segments[3].Seq != 3 {
		t.Fatalf("post-gap segments wrong: %+v", v1.Segments)
	}
	if !idx.Variants[0].Segments[1].Missing {
		t.Fatal("missing file not flagged")
	}
	recs := fl.Snapshot()
	if len(recs) != 2 {
		t.Fatalf("want 2 gap faults, got %d: %+v", len(recs), recs)
	}
	for _, r := range recs {
		if r.Code != fault.CodeIndexGap || r.Stage != "source" {
			t.Fatalf("unexpected record: %+v", r)
		}
	}
}

func TestLoadRejectsSingleVariant(t *testing.T) {
	root := t.TempDir()
	pl, _ := m3u8.NewMediaPlaylist(0, 4)
	pl.Close()
	master := m3u8.NewMasterPlaylist()
	master.Append("only.m3u8", pl, m3u8.VariantParams{Bandwidth: 1})
	path := filepath.Join(root, "master.m3u8")
	if err := os.WriteFile(path, master.Encode().Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	var fl fault.Log
	if _, err := Load(path, &fl); err == nil {
		t.Fatal("expected rejection of single-variant master")
	}
}
