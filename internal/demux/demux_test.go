package demux

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"archivist/internal/model"
)

func hexHash(p []byte) string {
	s := sha256.Sum256(p)
	return hex.EncodeToString(s[:])
}

// buildZip packs name->payload pairs into an in-memory ZIP.
func buildZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, payload := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildTar(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, payload := range files {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(payload)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		tw.Write(payload)
	}
	tw.Close()
	return buf.Bytes()
}

// buildZipDup emits two entries sharing one path (same or different payload).
func buildZipDup(t *testing.T, name string, p1, p2 []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, p := range [][]byte{p1, p2} {
		w, _ := zw.Create(name)
		w.Write(p)
	}
	zw.Close()
	return buf.Bytes()
}

func TestRejectsTraversalAndOversize(t *testing.T) {
	evil := buildZip(t, map[string][]byte{"../escape.bin": {1, 2, 3}})
	if _, err := ReadZIP(evil, DefaultLimits()); err == nil ||
		!strings.Contains(err.Error(), string(model.CodePathTraversal)) {
		t.Fatalf("traversal not rejected: %v", err)
	}
	small := Limits{MaxArchiveBytes: 4, MaxRecordBytes: 1 << 20}
	ok := buildZip(t, map[string][]byte{"manifest.json": make([]byte, 8)})
	if _, err := ReadZIP(ok, small); err == nil {
		t.Fatal("archive cap not enforced")
	}
}

func TestBuildIndexDedupAndConflict(t *testing.T) {
	frame := []byte("PAYLOAD-A")
	h := hexHash(frame)
	man := `{"version":1,"frames":[{"track_id":"v0","rendition":"master","seq":0,"window":0,"pts":"90000","duration":"3003","hash":"` + h + `","size":9}]}`
	files := map[string][]byte{
		"manifest.json":         []byte(man),
		"frame/v0/master/0.png": frame,
	}
	b, err := ReadZIP(buildZip(t, files), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err := BuildIndex(b); err != nil {
		t.Fatalf("index build: %v", err)
	}
	if len(FramesOf(b)) != 1 {
		t.Fatalf("expected single frame, got %d", len(FramesOf(b)))
	}
	// Two records sharing one coordinate with different payload hashes -> conflict.
	conflictZip := buildZipWith(t,
		zipEntry{"manifest.json", []byte(man)},
		zipEntry{"frame/v0/master/0.png", frame},
		zipEntry{"frame/v0/master/0.png", []byte("DIFFERENT-BYTES")},
	)
	b2, err := ReadZIP(conflictZip, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	err = BuildIndex(b2)
	if err == nil || !strings.Contains(err.Error(), string(model.CodeIndexConflict)) {
		t.Fatalf("want index conflict, got %v", err)
	}
}

// Same-hash duplicate path exercised in TestSameHashDedup.
func TestSameHashDedup(t *testing.T) {
	frame := []byte("PAYLOAD-A")
	h := hexHash(frame)
	man := `{"version":1,"frames":[{"track_id":"v0","rendition":"master","seq":0,"window":0,"pts":"90000","duration":"3003","hash":"` + h + `","size":9}]}`
	dup := buildZipWith(t,
		zipEntry{"manifest.json", []byte(man)},
		zipEntry{"frame/v0/master/0.png", frame},
		zipEntry{"frame/v0/master/0.png", frame},
	)
	b, err := ReadZIP(dup, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err := BuildIndex(b); err != nil {
		t.Fatalf("dedup failed: %v", err)
	}
	if len(FramesOf(b)) != 1 {
		t.Fatalf("same-hash duplicate not deduped: %d", len(FramesOf(b)))
	}
}

type zipEntry struct {
	name    string
	payload []byte
}

func buildZipWith(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRebuildFromSidecars(t *testing.T) {
	frame := []byte("IMG")
	sc := `{"track_id":"v0","rendition":"master","seq":3,"window":0,"pts":"99009","duration":"3003","hash":"` + hexHash(frame) + `"}`
	raw := buildTar(t, map[string][]byte{
		"sidecar/v0/master/3.json": []byte(sc),
		"frame/v0/master/3.png":    frame,
	})
	b, err := ReadTAR(raw, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err := BuildIndex(b); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	fs := FramesOf(b)
	if len(fs) != 1 || fs[0].PTS.Cmp(model.MustRat(99009, 1)) != 0 || fs[0].Seq != 3 {
		t.Fatalf("rebuilt frame wrong: %+v", fs)
	}
}

func TestTruncatedTarKeepsEntries(t *testing.T) {
	full := buildTar(t, map[string][]byte{
		"frame/v0/master/0.png": []byte("A"),
		"frame/v0/master/1.png": []byte("BB"),
	})
	cut := full[:len(full)-40]
	b, err := ReadTAR(cut, DefaultLimits())
	if err != nil {
		t.Fatalf("truncated tar should be soft, got %v", err)
	}
	if !b.Truncated || len(b.Records) == 0 {
		t.Fatal("truncation not signaled or entries lost")
	}
}

// FramesOf returns payload frame records for tests.
func FramesOf(b *Bundle) []*Record {
	var out []*Record
	for _, r := range b.Records {
		if r.Kind == KindFrame {
			out = append(out, r)
		}
	}
	return out
}
