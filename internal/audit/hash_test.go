package audit

import (
	"os"
	"path/filepath"
	"testing"

	"metaaudit/internal/source"
)

func buildIndex(t *testing.T, root string, missing bool) *source.Index {
	t.Helper()
	master := filepath.Join(root, "master.m3u8")
	pl0 := filepath.Join(root, "v0", "index.m3u8")
	pl1 := filepath.Join(root, "v1", "index.m3u8")
	seg := filepath.Join(root, "v0", "seg0.seg")
	if err := os.MkdirAll(filepath.Dir(seg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(pl1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(master, []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pl0, []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pl1, []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !missing {
		if err := os.WriteFile(seg, []byte("payload-bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &source.Index{
		Root:   root,
		Master: master,
		Variants: []source.Variant{
			{ID: "v0", Playlist: pl0, Segments: []source.Segment{
				{Seq: 0, Path: seg, Missing: missing},
			}},
			{ID: "v1", Playlist: pl1},
		},
	}
}

func TestDigestDeterministicAndSensitiveToBytes(t *testing.T) {
	root := t.TempDir()
	idx := buildIndex(t, root, false)
	d1, err := DigestInputs(idx)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := DigestInputs(idx)
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Fatal("digest not deterministic")
	}
	if err := os.WriteFile(filepath.Join(root, "v0", "seg0.seg"),
		[]byte("payload-BYTES"), 0o644); err != nil {
		t.Fatal(err)
	}
	d3, err := DigestInputs(idx)
	if err != nil {
		t.Fatal(err)
	}
	if d3 == d1 {
		t.Fatal("digest did not change when segment bytes changed")
	}
}

func TestDigestMissingPageStableButDistinct(t *testing.T) {
	root := t.TempDir()
	idx := buildIndex(t, root, true)
	d1, err := DigestInputs(idx)
	if err != nil {
		t.Fatal(err)
	}
	d2, _ := DigestInputs(idx)
	if d1 != d2 {
		t.Fatal("missing-page digest must be stable across runs")
	}
	idxPresent := buildIndex(t, t.TempDir(), false)
	d3, err := DigestInputs(idxPresent)
	if err != nil {
		t.Fatal(err)
	}
	if d3 == d1 {
		t.Fatal("missing and present page produced the same digest")
	}
}

func TestVerifyAllReportsMismatchAndMissing(t *testing.T) {
	root := t.TempDir()
	good := filepath.Join(root, "good.txt")
	bad := filepath.Join(root, "bad.txt")
	if err := os.WriteFile(good, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("actual"), 0o644); err != nil {
		t.Fatal(err)
	}
	goodHash, _ := FileSHA256(good)
	reports, mismatches := VerifyAll(map[string]string{
		good:                         goodHash,
		bad:                          "0000000000000000000000000000000000000000000000000000000000000000",
		filepath.Join(root, "ghost"): "deadbeef",
	})
	if mismatches != 2 || len(reports) != 3 {
		t.Fatalf("want 2 mismatches over 3 reports, got %d / %+v", mismatches, reports)
	}
	for _, r := range reports {
		if r.Path == good && !r.Match {
			t.Fatal("good file reported as mismatch")
		}
	}
}
