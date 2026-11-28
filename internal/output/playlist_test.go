package output

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"metaaudit/internal/align"
	"metaaudit/internal/fanout"
	"metaaudit/internal/fault"
	"metaaudit/internal/metadata"
	"metaaudit/internal/segfile"
)

// setup writes segment files for two variants:
// v0 seq0 ok, seq1 quarantined, seq2 ok
// v1 seq0 ok, seq1 skipped(gap),     seq2 ok
func setup(t *testing.T) (string, []fanout.VariantRun, *align.Alignment) {
	t.Helper()
	root := t.TempDir()
	mkSeg := func(variant string, seq int64, corrupt bool) (string, []byte) {
		dir := filepath.Join(root, "in", variant)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		frames := []segfile.Frame{
			{Tag: segfile.TagVTT, PTS: (seq + 1) * 90000,
				Payload: []byte("00:00:01.000 --> 00:00:02.000\nx")},
			{Tag: segfile.TagFILL, PTS: (seq + 1) * 90000,
				Payload: segfile.MakeFiller(uint64(seq+1), 40)},
		}
		data, err := segfile.Encode(frames)
		if err != nil {
			t.Fatal(err)
		}
		if corrupt {
			data[len(segfile.Magic)+20] ^= 0xAA
		}
		p := filepath.Join(dir, "seg.seg")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p, data
	}
	runs := make([]fanout.VariantRun, 2)
	for vi := 0; vi < 2; vi++ {
		variant := "v" + string(rune('0'+vi))
		run := fanout.VariantRun{VariantID: variant, Name: variant, Bandwidth: 500000}
		for seq := int64(0); seq < 3; seq++ {
			corrupt := vi == 0 && seq == 1
			p, _ := mkSeg(variant, seq, corrupt)
			missing := vi == 1 && seq == 1
			status := "ok"
			reason := ""
			if corrupt {
				status, reason = "quarantined", "crc mismatch"
			}
			if missing {
				status, reason = "skipped", "index gap"
			}
			run.Results = append(run.Results, metadata.SegmentResult{
				Variant: variant, Seq: seq, Path: p, Status: status, Reason: reason,
				DurationTicks: 180000,
			})
		}
		runs[vi] = run
	}
	var fl fault.Log
	a := align.Align(runs, &fl)
	return root, runs, a
}

func TestWriteStructureAndQuarantine(t *testing.T) {
	root, runs, a := setup(t)
	outDir := filepath.Join(root, "out")
	m, err := Write(outDir, runs, a)
	if err != nil {
		t.Fatal(err)
	}
	// Master + two media playlists + report.
	if _, err := os.Stat(m.MasterPath); err != nil {
		t.Fatalf("master missing: %v", err)
	}
	if len(m.MediaPaths) != 2 {
		t.Fatalf("media playlists = %d", len(m.MediaPaths))
	}
	if _, err := os.Stat(m.ReportPath); err != nil {
		t.Fatalf("report missing: %v", err)
	}
	// Healthy segments published; quarantined one isolated and not published.
	if _, err := os.Stat(filepath.Join(outDir, "v0", "seg0.seg")); err != nil {
		t.Fatalf("healthy segment missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "v0", "seg1.seg")); err == nil {
		t.Fatal("quarantined segment must not be published")
	}
	qPath := filepath.Join(outDir, "quarantine", "v0-seg1.seg")
	if _, err := os.Stat(qPath); err != nil {
		t.Fatalf("quarantine copy missing: %v", err)
	}
	// Media playlist for v0 contains no reference to seq1 but keeps seq2.
	v0pl, err := os.ReadFile(m.MediaPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(v0pl), "seg1.seg") {
		t.Fatalf("quarantined segment referenced in playlist:\n%s", v0pl)
	}
	if !strings.Contains(string(v0pl), "seg2.seg") {
		t.Fatal("later segment lost after quarantine")
	}
	// v1 gap uses standard EXT-X-GAP and retains the slot ordering.
	v1pl, err := os.ReadFile(m.MediaPaths[1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(v1pl), "#EXT-X-GAP") {
		t.Fatalf("gap segment not marked with EXT-X-GAP:\n%s", v1pl)
	}
}

func TestWriteIsDeterministic(t *testing.T) {
	root, runs, a := setup(t)
	out1 := filepath.Join(root, "out1")
	out2 := filepath.Join(root, "out2")
	m1, err := Write(out1, runs, a)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := Write(out2, runs, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.Published) != len(m1.Published) {
		t.Fatal("manifest row count differs between reruns")
	}
	for _, rel := range []string{"master.m3u8", "v0/index.m3u8", "v1/index.m3u8",
		"reports/segments.json"} {
		b1, e1 := os.ReadFile(filepath.Join(out1, rel))
		b2, e2 := os.ReadFile(filepath.Join(out2, rel))
		if e1 != nil || e2 != nil {
			t.Fatalf("read %s: %v %v", rel, e1, e2)
		}
		if string(b1) != string(b2) {
			t.Fatalf("non-deterministic output for %s", rel)
		}
	}
	if len(m1.Published) != 6 {
		t.Fatalf("report rows = %d", len(m1.Published))
	}
}

func TestMasterPlaylistReferencesEveryVariant(t *testing.T) {
	root, runs, a := setup(t)
	m, err := Write(filepath.Join(root, "out"), runs, a)
	if err != nil {
		t.Fatal(err)
	}
	master, err := os.ReadFile(m.MasterPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(master)
	if !strings.Contains(text, "v0/index.m3u8") || !strings.Contains(text, "v1/index.m3u8") {
		t.Fatalf("master does not reference both variants:\n%s", text)
	}
	if !strings.Contains(text, "#EXT-X-INDEPENDENT-SEGMENTS") {
		t.Fatal("master missing independent-segments tag")
	}
}
