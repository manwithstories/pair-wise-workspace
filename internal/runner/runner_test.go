package runner

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"pairflow/internal/index"
	"pairflow/internal/manifest"
	"pairflow/internal/model"
)

// encodeTS is a compact TS fixture builder shared by runner tests. It produces
// well-formed 188-byte packets with monotonic PTS and periodic IDR markers.
func encodeTS(t *testing.T, frames int, startPTS, step int64, keyEvery int, corruptPacket int) []byte {
	t.Helper()
	var buf bytes.Buffer
	var cc byte
	for f := 0; f < frames; f++ {
		pts := startPTS + int64(f)*step
		ts := encodePTS(pts)
		var nal byte
		if keyEvery > 0 && f%keyEvery == 0 {
			nal = 0x65 // IDR
		} else {
			nal = 0x61 // non-IDR
		}
		es := []byte{0x00, 0x00, 0x01, 0x09, 0x00, 0x00, 0x01, nal}
		pes := append([]byte{0x00, 0x00, 0x01, 0xE0, 0x00, 0x00, 0x80, 0x80, 0x05}, ts...)
		pes = append(pes, es...)
		payload := make([]byte, 184)
		copy(payload, pes)
		pkt := make([]byte, 188)
		pkt[0] = 0x47
		pkt[1] = 0x40 | 0x00
		pkt[2] = 0x10
		pkt[3] = 0x10 | (cc & 0x0F)
		cc++
		copy(pkt[4:], payload)
		if f == corruptPacket {
			pkt[0] = 0x00 // break sync byte
		}
		buf.Write(pkt)
	}
	return buf.Bytes()
}

func encodePTS(pts int64) []byte {
	return []byte{
		0x21 | byte((pts>>29)&0x0E),
		byte(pts >> 22),
		byte(pts>>14) | 0x01,
		byte(pts >> 7),
		byte(pts<<1) | 0x01,
	}
}

func writeFixtureManifest(t *testing.T, dir string, segments [][]byte) string {
	t.Helper()
	var playlist bytes.Buffer
	playlist.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:0\n")
	for i, data := range segments {
		name := segmentFile(i)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		playlist.WriteString("#EXTINF:4.0,\n" + name + "\n")
	}
	playlist.WriteString("#EXT-X-ENDLIST\n")
	path := filepath.Join(dir, "index.m3u8")
	if err := os.WriteFile(path, playlist.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func segmentFile(i int) string {
	return "seg-" + string(rune('a'+i)) + ".ts"
}

func loadManifest(t *testing.T, path string) *manifest.Manifest {
	t.Helper()
	m, _, err := manifest.ParseHLS(path)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestScanAndRunClean(t *testing.T) {
	dir := t.TempDir()
	data := [][]byte{
		encodeTS(t, 6, 0, 3003, 3, -1),
		encodeTS(t, 6, 18018, 3003, 3, -1),
	}
	manifestPath := writeFixtureManifest(t, dir, data)
	m := loadManifest(t, manifestPath)
	indexPath := filepath.Join(dir, "idx.json")

	scanRes, err := Scan(context.Background(), m, indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(scanRes.Index.Segments) != 2 {
		t.Fatalf("segments = %d", len(scanRes.Index.Segments))
	}
	for _, seg := range scanRes.Index.Segments {
		if seg.State != model.StateScanned {
			t.Fatalf("seg %d state = %s", seg.Index, seg.State)
		}
		if len(seg.Issues) != 0 {
			t.Fatalf("clean segment has issues: %+v", seg.Issues)
		}
	}
	if scanRes.FirstBad != nil {
		t.Fatalf("clean stream reports bad packet: %+v", scanRes.FirstBad)
	}

	outDir := filepath.Join(dir, "out")
	runRes, err := Run(context.Background(), scanRes.Index, RunConfig{
		Workers: 2, OutDir: outDir, IndexPath: indexPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if runRes.Processed != 2 {
		t.Fatalf("processed = %d, want 2", runRes.Processed)
	}
	for _, seg := range scanRes.Index.Segments {
		if seg.State != model.StateDone || seg.Sha256 == "" {
			t.Fatalf("seg %d not done: %+v", seg.Index, seg)
		}
	}
	if _, err := os.Stat(filepath.Join(outDir, "report.json")); err != nil {
		t.Fatalf("report missing: %v", err)
	}
}

func TestResumeSkipsDoneSegments(t *testing.T) {
	dir := t.TempDir()
	data := [][]byte{
		encodeTS(t, 4, 0, 3003, 2, -1),
		encodeTS(t, 4, 12012, 3003, 2, -1),
		encodeTS(t, 4, 24024, 3003, 2, -1),
	}
	manifestPath := writeFixtureManifest(t, dir, data)
	m := loadManifest(t, manifestPath)
	indexPath := filepath.Join(dir, "idx.json")
	scanRes, err := Scan(context.Background(), m, indexPath)
	if err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")

	first, err := Run(context.Background(), scanRes.Index, RunConfig{
		Workers: 2, StopAfter: 2, OutDir: outDir, IndexPath: indexPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Processed != 2 || first.ResumeMillis != 0 {
		t.Fatalf("first run: processed=%d resume=%d", first.Processed, first.ResumeMillis)
	}

	// Reload the persisted index and resume without StopAfter.
	reloaded, err := index.Load(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Completed != 2 {
		t.Fatalf("persisted completed = %d, want 2", reloaded.Completed)
	}
	second, err := Run(context.Background(), reloaded, RunConfig{
		Workers: 2, OutDir: outDir, IndexPath: indexPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Processed != 1 || second.Skipped != 2 {
		t.Fatalf("resume: processed=%d skipped=%d", second.Processed, second.Skipped)
	}
	if second.ResumeMillis == 0 {
		t.Fatal("resume run should report non-zero resume_ms")
	}
	if reloaded.Completed != 3 {
		t.Fatalf("final completed = %d, want 3", reloaded.Completed)
	}
}

func TestCorruptionLocatesSegmentAndPacket(t *testing.T) {
	dir := t.TempDir()
	data := [][]byte{
		encodeTS(t, 4, 0, 3003, 2, -1),
		encodeTS(t, 4, 12012, 3003, 2, 1), // corrupt packet index 1
	}
	manifestPath := writeFixtureManifest(t, dir, data)
	m := loadManifest(t, manifestPath)
	scanRes, err := Scan(context.Background(), m, filepath.Join(dir, "idx.json"))
	if err != nil {
		t.Fatal(err)
	}
	if scanRes.FirstBad == nil {
		t.Fatal("expected first bad packet")
	}
	if scanRes.FirstBad.SegmentIndex != 1 || scanRes.FirstBad.PacketIndex != 1 {
		t.Fatalf("first bad = %+v", scanRes.FirstBad)
	}
	if scanRes.FirstBad.PacketOffset != int64(188) {
		t.Fatalf("offset = %d, want 188", scanRes.FirstBad.PacketOffset)
	}
	// Neighbouring segment carries an inferred boundary record.
	var propagated bool
	for _, is := range scanRes.Index.Segments[0].Issues {
		if is.Class == model.IssuePropagated && is.Confidence == model.ConfidenceInferred {
			propagated = true
		}
	}
	if !propagated {
		t.Fatal("damage boundary not propagated to previous segment")
	}
}

func TestRunCancellationLeavesNoFalseDone(t *testing.T) {
	dir := t.TempDir()
	var data [][]byte
	for i := 0; i < 4; i++ {
		data = append(data, encodeTS(t, 3, int64(i)*9009, 3003, 1, -1))
	}
	manifestPath := writeFixtureManifest(t, dir, data)
	m := loadManifest(t, manifestPath)
	indexPath := filepath.Join(dir, "idx.json")
	scanRes, err := Scan(context.Background(), m, indexPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancelled: nothing may be marked done
	res, err := Run(ctx, scanRes.Index, RunConfig{
		Workers: 2, OutDir: filepath.Join(dir, "out"), IndexPath: indexPath,
	})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if res.Processed != 0 {
		t.Fatalf("processed after cancel = %d, want 0", res.Processed)
	}
	reloaded, err := index.Load(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, seg := range reloaded.Segments {
		if seg.State == model.StateDone {
			t.Fatalf("segment %d falsely done after cancel", seg.Index)
		}
	}
}
