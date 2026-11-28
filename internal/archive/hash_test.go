package archive

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"archivecheck/internal/media"
)

func TestWriterAtomicCommitAndVerify(t *testing.T) {
	root := t.TempDir()
	w, err := NewWriter(root, 4)
	if err != nil {
		t.Fatal(err)
	}
	payloads := [][]byte{[]byte("aaaa"), []byte("bb"), []byte("cccccc"), []byte("d")}
	spec := SegmentSpec{ID: "0000", Frames: 4, FirstIndex: 0, LastIndex: 3, FirstTimeNs: 0, LastTimeNs: 3}
	rec, err := w.WriteSegment(spec, payloads)
	if err != nil {
		t.Fatal(err)
	}
	// Temp file must be gone after atomic rename.
	if _, err := os.Stat(filepath.Join(root, rec.Path) + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temp file survived commit")
	}
	if rec.Bytes == 0 || len(rec.SHA256) != 64 {
		t.Fatalf("rec=%+v", rec)
	}
	if err := VerifySegment(root, rec); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	got, err := ReadIndex(indexPath(root))
	if err != nil || len(got) != 1 || got[0].SHA256 != rec.SHA256 {
		t.Fatalf("index=%+v err=%v", got, err)
	}
	// Flip a payload byte: verification must fail with recoverable hash fault.
	path := filepath.Join(root, rec.Path)
	data, _ := os.ReadFile(path)
	data[len(data)-1] ^= 0xff
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	err = VerifySegment(root, rec)
	f, ok := media.AsFault(err)
	if !ok || f.Code != media.FaultHashMismatch || !f.Recoverable {
		t.Fatalf("want recoverable hash mismatch, got %v", err)
	}
}

func TestReadIndexCorrupt(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "index", "segments.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"garbage":    "not json\n",
		"incomplete": `{"id":"x"}` + "\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := ReadIndex(path)
		f, ok := media.AsFault(err)
		if !ok || f.Code != media.FaultIndexCorrupt {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, err := ReadIndex(filepath.Join(root, "missing.jsonl")); err != nil || got != nil {
		t.Fatalf("missing index should be empty: %v %v", got, err)
	}
}

func TestPrepareSkipsVerifiedAndDropsBroken(t *testing.T) {
	root := t.TempDir()
	w, _ := NewWriter(root, 2)
	specs := w.Specs(6, func(i int) int64 { return int64(i * 10) })
	good, err := w.WriteSegment(specs[0], [][]byte{[]byte("a"), []byte("b")})
	if err != nil {
		t.Fatal(err)
	}
	bad, err := w.WriteSegment(specs[1], [][]byte{[]byte("c"), []byte("d")})
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Flush()

	// Corrupt the second segment.
	path := filepath.Join(root, bad.Path)
	data, _ := os.ReadFile(path)
	data[9] ^= 0x01
	_ = os.WriteFile(path, data, 0o644)

	w2, err := NewWriter(root, 2)
	if err != nil {
		t.Fatal(err)
	}
	skip, err := w2.Prepare(specs)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := skip[good.ID]; !ok {
		t.Fatal("verified segment not skipped")
	}
	if _, ok := skip[bad.ID]; ok {
		t.Fatal("corrupt segment skipped")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("corrupt segment not removed for rewrite")
	}
	if len(w2.Records()) != 1 {
		t.Fatalf("records=%d", len(w2.Records()))
	}
}

func TestPrepareRejectsDuplicateAndOutOfRange(t *testing.T) {
	root := t.TempDir()
	w, _ := NewWriter(root, 2)
	specs := w.Specs(4, func(i int) int64 { return int64(i) })
	// Hand-write an index claiming two records with the same start.
	rec := SegmentFile{ID: "0000", Path: "segments/0000.dat", Frames: 2, FirstIndex: 0, LastIndex: 1,
		Bytes: 20, SHA256: strings.Repeat("a", 64)}
	if err := WriteIndex(indexPath(root), []SegmentFile{rec, rec}); err != nil {
		t.Fatal(err)
	}
	w2, _ := NewWriter(root, 2)
	_, err := w2.Prepare(specs)
	f, ok := media.AsFault(err)
	if !ok || f.Code != media.FaultIndexDuplicate {
		t.Fatalf("want duplicate, got %v", err)
	}

	out := rec
	out.FirstIndex, out.LastIndex = 99, 100
	if err := WriteIndex(indexPath(root), []SegmentFile{out}); err != nil {
		t.Fatal(err)
	}
	w3, _ := NewWriter(root, 2)
	_, err = w3.Prepare(specs)
	f, ok = media.AsFault(err)
	if !ok || f.Code != media.FaultIndexOutOfRange {
		t.Fatalf("want out_of_range, got %v", err)
	}
}

func TestQuarantineRoundTrip(t *testing.T) {
	root := t.TempDir()
	w, _ := NewWriter(root, 2)
	if err := w.AppendQuarantine(QuarantineNote{Frame: 3, Code: "hash_mismatch", Track: "v1"}, 3); err != nil {
		t.Fatal(err)
	}
	if err := w.AppendQuarantine(QuarantineNote{Frame: 5, Code: "truncated_image"}, 5); err != nil {
		t.Fatal(err)
	}
	notes, err := ReadQuarantine(root)
	if err != nil || len(notes) != 2 || notes[0].Frame != 3 || notes[1].Frame != 5 {
		t.Fatalf("notes=%+v err=%v", notes, err)
	}
}
