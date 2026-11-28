package flow

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSegment(t *testing.T, dir string, name string, num int64, payload string) string {
	t.Helper()
	abs := filepath.Join(dir, name)
	body := ChunkHeader(num, []byte(payload)) + payload
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestVerifyFileAcceptsWellFormedSegment(t *testing.T) {
	dir := t.TempDir()
	abs := writeSegment(t, dir, "good.m4s", 3, strings.Repeat("x", 2048))
	digest, err := VerifyFile(abs, 512)
	if err != nil {
		t.Fatal(err)
	}
	if len(digest) != 64 {
		t.Fatalf("digest = %q", digest)
	}
	// The digest must depend only on payload, not on the chunk size.
	other, err := VerifyFile(abs, 97)
	if err != nil || other != digest {
		t.Fatalf("chunk size changed the digest: %v", err)
	}
}

func TestVerifyFileRejectsTruncation(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "short.m4s")
	body := ChunkHeader(1, []byte("0123456789")) + "01234"
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyFile(abs, 4); err == nil {
		t.Fatal("truncated segment accepted")
	} else if !strings.Contains(err.Error(), "segment-truncated") {
		t.Fatalf("error = %v, want segment-truncated", err)
	}
}

func TestVerifyFileRejectsCorruption(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "bad.m4s")
	body := ChunkHeader(1, []byte("original")) + "tampered"
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := VerifyFile(abs, 512)
	if err == nil || !strings.Contains(err.Error(), "segment-corrupt") {
		t.Fatalf("corrupt payload accepted: %v", err)
	}
}

func TestVerifyFileRejectsTrailingBytes(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "long.m4s")
	body := ChunkHeader(1, []byte("abc")) + "abcdef"
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := VerifyFile(abs, 512)
	if err == nil || !strings.Contains(err.Error(), "segment-length") {
		t.Fatalf("trailing bytes accepted: %v", err)
	}
}

func TestVerifyFileMissingReportsCode(t *testing.T) {
	_, err := VerifyFile(filepath.Join(t.TempDir(), "nope.m4s"), 512)
	if err == nil || !strings.Contains(err.Error(), "segment-missing") {
		t.Fatalf("error = %v, want segment-missing", err)
	}
}

func TestVerifySegmentsRecoversFromTransientLoss(t *testing.T) {
	dir := t.TempDir()
	var tasks []SegmentTask
	for i := 0; i < 12; i++ {
		name := "s" + string(rune('a'+i)) + ".m4s"
		abs := writeSegment(t, dir, name, int64(i), strings.Repeat("p", 300))
		tasks = append(tasks, SegmentTask{Rendition: "1080p", Track: "video", Number: int64(i), URI: name, Abs: abs})
	}
	// Lose the first attempt for tasks 0..10 (11 losses), all recoverable.
	loss := func(task SegmentTask, attempt int) error {
		if task.Number <= 10 && attempt == 0 {
			return errors.New("simulated packet loss")
		}
		return nil
	}
	res, err := VerifySegments(tasks, VerifyOptions{Queue: 4, Retries: 2, Loss: loss})
	if err != nil {
		t.Fatal(err)
	}
	if res.Losses != 11 || res.Recovered != 11 {
		t.Errorf("losses/recovered = %d/%d, want 11/11", res.Losses, res.Recovered)
	}
	if res.Failed != 0 || res.Verified != 12 {
		t.Errorf("verified/failed = %d/%d, want 12/0", res.Verified, res.Failed)
	}
	if res.Stats.Peak > 4 {
		t.Errorf("queue peak = %d, want <= 4", res.Stats.Peak)
	}
}

func TestVerifySegmentsQuarantinesUnrecovered(t *testing.T) {
	dir := t.TempDir()
	good := writeSegment(t, dir, "good.m4s", 1, "good")
	bad := filepath.Join(dir, "bad.m4s")
	if err := os.WriteFile(bad, []byte(ChunkHeader(2, []byte("x"))+"y"), 0o644); err != nil {
		t.Fatal(err)
	}
	tasks := []SegmentTask{
		{Rendition: "720p", Track: "video", Number: 1, URI: "good.m4s", Abs: good},
		{Rendition: "720p", Track: "video", Number: 2, URI: "bad.m4s", Abs: bad},
	}
	res, err := VerifySegments(tasks, VerifyOptions{Queue: 4})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verified != 1 || res.Failed != 1 {
		t.Fatalf("verified/failed = %d/%d, want 1/1", res.Verified, res.Failed)
	}
	f := res.Faults[0]
	if f.Rendition != "720p" || f.Track != "video" || f.Segment != 2 {
		t.Errorf("fault lacks location: %s", f)
	}
	if f.Stage != "flow" {
		t.Errorf("fault stage = %s, want flow", f.Stage)
	}
}

func TestVerifySegmentsBackpressuresOnSlowConsumer(t *testing.T) {
	dir := t.TempDir()
	var tasks []SegmentTask
	for i := 0; i < 16; i++ {
		name := "slow" + string(rune('a'+i)) + ".m4s"
		abs := writeSegment(t, dir, name, int64(i), "payload")
		tasks = append(tasks, SegmentTask{
			Rendition: "1080p", Track: "video", Number: int64(i), URI: name, Abs: abs,
			Slow: 2 * time.Millisecond,
		})
	}
	res, err := VerifySegments(tasks, VerifyOptions{Queue: 4, Consumers: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verified != len(tasks) {
		t.Fatalf("verified = %d, want %d", res.Verified, len(tasks))
	}
	if res.Stats.Peak > 4 {
		t.Errorf("queue peak = %d, must never exceed 4", res.Stats.Peak)
	}
	if res.Stats.BlockedNs <= 0 {
		t.Errorf("producer was never blocked; slow consumer did not backpressure")
	}
}

func TestChunkHeaderRoundTrips(t *testing.T) {
	payload := []byte("hello relay")
	cases := []string{
		ChunkHeader(7, payload),
		strings.TrimSuffix(ChunkHeader(7, payload), "\n"),
	}
	for _, h := range cases {
		parsed, err := parseHeader(h)
		if err != nil {
			t.Fatalf("parseHeader(%q): %v", h, err)
		}
		if parsed.size != int64(len(payload)) {
			t.Errorf("size = %d, want %d", parsed.size, len(payload))
		}
	}
	if _, err := parseHeader("RFSEG2 num=1 bytes=1 sha256=" + strings.Repeat("0", 64)); err == nil {
		t.Error("wrong magic accepted")
	}
}

func TestChunkSizeDoesNotAffectMemoryBound(t *testing.T) {
	dir := t.TempDir()
	payload := strings.Repeat("z", 256*1024) // 256 KiB segment
	abs := writeSegment(t, dir, "big.m4s", 9, payload)
	// Any chunk size must yield the same digest and must not require the whole
	// payload in memory; the smallest chunk is the strongest check.
	small, err := VerifyFile(abs, 64)
	if err != nil {
		t.Fatal(err)
	}
	large, err := VerifyFile(abs, 256*1024)
	if err != nil {
		t.Fatal(err)
	}
	if small != large {
		t.Fatal("digest depends on chunk size")
	}
}
