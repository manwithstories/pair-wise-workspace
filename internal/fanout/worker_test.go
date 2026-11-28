package fanout

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"metaaudit/internal/fault"
	"metaaudit/internal/segfile"
	"metaaudit/internal/source"
)

// buildIndex writes two variants, three segments each. v0 corrupts segment 1
// (CRC), v1 corrupts segment 2 (truncation); the variants must recover
// independently.
func buildIndex(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for vi := 0; vi < 2; vi++ {
		dir := filepath.Join(root, "v"+string(rune('0'+vi)))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for s := 0; s < 3; s++ {
			frames := []segfile.Frame{
				{Tag: segfile.TagVTT, PTS: int64(s+1) * 90000,
					Payload: []byte("00:00:01.000 --> 00:00:02.000\nx")},
				{Tag: segfile.TagFILL, PTS: int64(s+1) * 90000,
					Payload: segfile.MakeFiller(uint64(vi*10+s), 48)},
			}
			data, err := segfile.Encode(frames)
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(dir, "seg"+string(rune('0'+s))+".seg")
			switch {
			case vi == 0 && s == 1:
				data[30] ^= 0xFF // CRC fault
			case vi == 1 && s == 2:
				data = data[:len(data)-8] // truncation
			}
			if err := os.WriteFile(p, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

func indexFrom(root string) *source.Index {
	idx := &source.Index{Root: root}
	for vi := 0; vi < 2; vi++ {
		id := "v" + string(rune('0'+vi))
		var segs []source.Segment
		for s := 0; s < 3; s++ {
			segs = append(segs, source.Segment{
				Seq:      int64(s),
				URI:      "seg" + string(rune('0'+s)) + ".seg",
				Path:     filepath.Join(root, id, "seg"+string(rune('0'+s))+".seg"),
				Duration: 2.0,
			})
		}
		idx.Variants = append(idx.Variants, source.Variant{
			ID: id, Name: id, Bandwidth: uint32(500000 * (vi + 1)), Segments: segs,
		})
	}
	return idx
}

func TestRunAllVariantsConcurrently(t *testing.T) {
	root := buildIndex(t)
	var fl fault.Log
	runs, err := Run(context.Background(), indexFrom(root), &fl, Options{ClockRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("runs = %d", len(runs))
	}
	for _, run := range runs {
		if len(run.Results) != 3 {
			t.Fatalf("%s processed %d segments", run.VariantID, len(run.Results))
		}
		for _, r := range run.Results {
			if r.DurationTicks != 180000 {
				t.Fatalf("%s seq %d duration ticks = %d", run.VariantID, r.Seq, r.DurationTicks)
			}
		}
	}
	// Each variant isolates its own fault; the other variant's segments stay ok.
	status := map[string]map[int64]string{}
	for _, run := range runs {
		status[run.VariantID] = map[int64]string{}
		for _, r := range run.Results {
			status[run.VariantID][r.Seq] = r.Status
		}
	}
	if status["v0"][1] != "quarantined" || status["v0"][0] != "ok" || status["v0"][2] != "ok" {
		t.Fatalf("v0 isolation wrong: %+v", status["v0"])
	}
	if status["v1"][2] != "quarantined" || status["v1"][0] != "ok" {
		t.Fatalf("v1 isolation wrong: %+v", status["v1"])
	}
	if !fl.HasCode(fault.CodeCRC) || !fl.HasCode(fault.CodeTruncated) {
		t.Fatalf("faults missing: %+v", fl.Snapshot())
	}
}

func TestInterruptStopsAfterN(t *testing.T) {
	root := buildIndex(t)
	var fl fault.Log
	ctx := context.Background()
	runs, err := Run(ctx, indexFrom(root), &fl, Options{ClockRate: 90000, InterruptAfter: 3})
	if err != nil {
		t.Fatalf("interrupt is cooperative, not an error: %v", err)
	}
	processed := 0
	for _, run := range runs {
		processed += len(run.Results)
	}
	if processed != 3 {
		t.Fatalf("want exactly 3 processed segments before interrupt, got %d", processed)
	}
}

func TestContextCancellation(t *testing.T) {
	root := buildIndex(t)
	var fl fault.Log
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Run(ctx, indexFrom(root), &fl, Options{ClockRate: 90000})
	if err != context.Canceled {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestDiscontinuityRecorded(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "v0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := segfile.Encode([]segfile.Frame{{Tag: segfile.TagSEI, PTS: 90000, Payload: []byte("x")}})
	if err := os.WriteFile(filepath.Join(dir, "seg0.seg"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	idx := &source.Index{Root: root, Variants: []source.Variant{{
		ID: "v0", Name: "v0",
		Segments: []source.Segment{{Seq: 0, Path: filepath.Join(dir, "seg0.seg"),
			Duration: 1.0, Discontinuity: true}},
	}}}
	var fl fault.Log
	if _, err := Run(context.Background(), idx, &fl, Options{}); err != nil {
		t.Fatal(err)
	}
	if !fl.HasCode(fault.CodeDiscontinuity) {
		t.Fatal("discontinuity not recorded")
	}
}
