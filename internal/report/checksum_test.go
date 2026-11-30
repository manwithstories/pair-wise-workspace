package report

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"pairflow/internal/index"
	"pairflow/internal/model"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestComputeSegmentsOrderIndependent(t *testing.T) {
	dir := t.TempDir()
	// Names written out of order; sorted hashing must still be stable.
	files := map[string]string{
		"000002.out": "CCC",
		"000000.out": "AAA",
		"000001.out": "BBB",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := ComputeSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	if sum.SegmentCount != 3 {
		t.Fatalf("count = %d, want 3", sum.SegmentCount)
	}
	// Recompute against the in-order concatenation independently.
	want := sha256Hex([]byte("AAABBBCCC"))
	if sum.Segments != want {
		t.Fatalf("hash = %s, want %s", sum.Segments, want)
	}
}

func TestVerifyConsistencyAndDamage(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 3; i++ {
		if err := os.WriteFile(filepath.Join(dir, outputName(i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	idx := &index.Index{
		SchemaVersion: index.SchemaVersion,
		Segments: []index.SegmentRecord{
			{Index: 0, URI: "a.ts", State: model.StateDone},
			{Index: 1, URI: "b.ts", State: model.StateDone, Issues: []model.Issue{{
				Class: model.IssueBadSync, Confidence: model.ConfidenceDirect,
				SegmentIndex: 1, PacketOffset: 188, PacketIndex: 1,
			}}},
			{Index: 2, URI: "c.ts", State: model.StateDone},
		},
	}
	res, err := Verify(idx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Complete || !res.Consistent {
		t.Fatalf("complete=%v consistent=%v", res.Complete, res.Consistent)
	}
	if res.SegmentsBad != 1 {
		t.Fatalf("bad = %d, want 1", res.SegmentsBad)
	}
	if res.FirstBad == nil || res.FirstBad.SegmentIndex != 1 || res.FirstBad.PacketOffset != 188 {
		t.Fatalf("first bad = %+v", res.FirstBad)
	}
}

func TestVerifyDetectsMissingOutput(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	idx := &index.Index{
		Segments: []index.SegmentRecord{
			{Index: 0, State: model.StateDone}, // no output file on disk
		},
	}
	res, err := Verify(idx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Consistent {
		t.Fatal("missing output must break consistency")
	}
}

