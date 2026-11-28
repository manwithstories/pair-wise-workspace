package archive

import (
	"os"
	"path/filepath"
	"testing"

	"archivecheck/internal/media"
)

func buildSegments(t *testing.T) (string, []SegmentFile, [][]byte) {
	t.Helper()
	root := t.TempDir()
	w, _ := NewWriter(root, 2)
	payloads := [][]byte{[]byte("one"), []byte("two2"), []byte("three"), []byte("f")}
	specs := w.Specs(len(payloads), func(i int) int64 { return int64(i * 100) })
	for _, s := range specs {
		if _, err := w.WriteSegment(s, payloads[s.FirstIndex:s.LastIndex+1]); err != nil {
			t.Fatal(err)
		}
	}
	return root, w.Records(), payloads
}

func TestRebuildIndexSequential(t *testing.T) {
	root, records, payloads := buildSegments(t)
	entries, fallbacks, err := RebuildIndex(root, records, nil)
	if err != nil || fallbacks != 0 || len(entries) != len(payloads) {
		t.Fatalf("entries=%d fallbacks=%d err=%v", len(entries), fallbacks, err)
	}
	lk, err := NewLookup(entries, len(payloads))
	if err != nil {
		t.Fatal(err)
	}
	segs := map[string]SegmentFile{}
	for _, r := range records {
		segs[r.ID] = r
	}
	for i, want := range payloads {
		got, err := ReadFrame(root, lk, i, segs)
		if err != nil || string(got) != string(want) {
			t.Fatalf("frame %d: %q err=%v", i, got, err)
		}
	}
}

func TestLookupRejectsDuplicateAndOutOfRange(t *testing.T) {
	good := IndexEntry{Index: 1, SegmentID: "0000", Offset: 0, Length: 4, SHA256: "x"}
	entries := []IndexEntry{good, good}
	_, err := NewLookup(entries, 4)
	f, ok := media.AsFault(err)
	if !ok || f.Code != media.FaultIndexDuplicate {
		t.Fatalf("want duplicate, got %v", err)
	}
	bad := []IndexEntry{{Index: 9, SegmentID: "0000", Offset: 0, Length: 1}}
	_, err = NewLookup(bad, 4)
	f, ok = media.AsFault(err)
	if !ok || f.Code != media.FaultIndexOutOfRange {
		t.Fatalf("want out_of_range, got %v", err)
	}
	if _, ok := mustLookup(t, entries[:1]).Get(2); ok {
		t.Fatal("absent frame reported present")
	}
}

func mustLookup(t *testing.T, e []IndexEntry) *Lookup {
	t.Helper()
	l, err := NewLookup(e, 4)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestRebuildCountsFallbackOnTruncatedSegment(t *testing.T) {
	root, records, _ := buildSegments(t)
	// Truncate the second segment half-way through a frame.
	path := filepath.Join(root, records[1].Path)
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, data[:len(data)-3], 0o644); err != nil {
		t.Fatal(err)
	}
	records[1].Bytes = int64(len(data) - 3)
	_, fallbacks, err := RebuildIndex(root, records, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fallbacks != 1 {
		t.Fatalf("fallbacks=%d want 1", fallbacks)
	}
}

func TestReadFrameDetectsTamper(t *testing.T) {
	root, records, _ := buildSegments(t)
	entries, _, err := RebuildIndex(root, records, nil)
	if err != nil {
		t.Fatal(err)
	}
	lk, _ := NewLookup(entries, 4)
	segs := map[string]SegmentFile{}
	for _, r := range records {
		segs[r.ID] = r
	}
	path := filepath.Join(root, records[0].Path)
	data, _ := os.ReadFile(path)
	data[9] ^= 0xff // inside first payload
	_ = os.WriteFile(path, data, 0o644)
	_, err = ReadFrame(root, lk, 0, segs)
	f, ok := media.AsFault(err)
	if !ok || f.Code != media.FaultHashMismatch || !f.Recoverable {
		t.Fatalf("want recoverable hash mismatch, got %v", err)
	}
	// Quarantined frames are skipped by rebuild and cannot be read.
	entries2, _, _ := RebuildIndex(root, records, map[int]bool{3: true})
	if len(entries2) != 3 {
		t.Fatalf("quarantine not honoured: %d entries", len(entries2))
	}
}
