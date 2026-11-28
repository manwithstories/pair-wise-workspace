package recover

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/clearliu/archivectl/internal/catalog"
	"github.com/clearliu/archivectl/internal/fault"
	"github.com/go-audio/audio"
	"github.com/go-audio/wav"
)

const (
	testCh   = 2
	testBits = 24
	testRate = 48000
)

// tone builds n frames of deterministic, distinguishable per-channel audio.
func tone(n int, seed int32) []int32 {
	out := make([]int32, n*testCh)
	for i := 0; i < n; i++ {
		out[i*testCh] = ((int32(i) * 1000) + seed) & 0x7fffff
		out[i*testCh+1] = ((-int32(i) * 700) + seed) & 0x7fffff
	}
	return out
}

func writeWAV(t *testing.T, path string, samples []int32) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := wav.NewEncoder(f, int(testRate), testBits, testCh, 1)
	enc.Write(&audio.IntBuffer{
		Data:           toInts(samples),
		Format:         &audio.Format{NumChannels: testCh, SampleRate: int(testRate)},
		SourceBitDepth: testBits,
	})
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func toInts(s []int32) []int {
	out := make([]int, len(s))
	for i, v := range s {
		out[i] = int(v)
	}
	return out
}

func digestBlocks(samples []int32, chunk int64) []catalog.ChunkDigest {
	var out []catalog.ChunkDigest
	n := int64(len(samples) / testCh)
	for start := int64(0); start < n; start += chunk {
		end := start + chunk
		if end > n {
			end = n
		}
		out = append(out, catalog.ChunkDigest{
			Start:  start,
			Frames: end - start,
			SHA256: HashSamples(samples[start*testCh:end*testCh], testBits),
		})
	}
	return out
}

// manifestFor writes samples to dir/<id>.wav and wires it into a manifest copy.
func manifestFor(t *testing.T, dir, id, role string, samples []int32, chunk int64) catalog.Copy {
	t.Helper()
	f := filepath.Join(dir, id+".wav")
	writeWAV(t, f, samples)
	n := int64(len(samples) / testCh)
	return catalog.Copy{
		ID: id, Path: f, Role: role,
		Range:     catalog.FrameRange{Start: 0, End: n},
		ChunkSize: chunk,
		Chunks:    digestBlocks(samples, chunk),
	}
}

func newManifest(copies ...catalog.Copy) *catalog.Manifest {
	return &catalog.Manifest{
		Version: 1,
		Project: "unit",
		Layout:  catalog.LayoutClaim{Name: "stereo", Channels: testCh, Map: map[string]string{"0": "L", "1": "R"}},
		Target:  catalog.Target{Name: "pcm48-24-4", SampleRate: 48000, BitDepth: 24, Channels: 4, Layout: "quad"},
		Copies:  copies,
	}
}

func TestRestoreClean(t *testing.T) {
	dir := t.TempDir()
	src := tone(40, 7)
	c := manifestFor(t, dir, "primary", "primary", src, 10)
	res, err := Restore(newManifest(c), Options{ChunkSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Frames != 40 || res.BackupFrames != 0 {
		t.Fatalf("frames=%d backup=%d", res.Frames, res.BackupFrames)
	}
	for i := range src {
		if res.Samples[i] != src[i] {
			t.Fatalf("sample %d = %d want %d", i, res.Samples[i], src[i])
		}
	}
	if len(res.Blocks) != 4 {
		t.Fatalf("blocks=%d want 4", len(res.Blocks))
	}
}

func TestRestoreTruncatedPrimaryFromBackup(t *testing.T) {
	dir := t.TempDir()
	src := tone(40, 11)
	c := manifestFor(t, dir, "primary", "primary", src, 10)
	b := manifestFor(t, dir, "backup", "backup", src, 10)
	// Truncate the primary on disk to 22 frames, leaving a partial frame tail.
	fs := testCh * testBits / 8
	if err := os.Truncate(c.Path, int64(44+22*fs)); err != nil {
		t.Fatal(err)
	}
	res, err := Restore(newManifest(c, b), Options{ChunkSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.BackupFrames != 20 {
		t.Fatalf("backup frames=%d want 20", res.BackupFrames)
	}
	for i := range src {
		if res.Samples[i] != src[i] {
			t.Fatalf("sample %d = %d want %d", i, res.Samples[i], src[i])
		}
	}
	var fromBackup int
	for _, bl := range res.Blocks {
		if bl.FromBackup {
			fromBackup++
		}
	}
	if fromBackup != 2 {
		t.Fatalf("blocks from backup=%d want 2", fromBackup)
	}
}

func TestRestoreUnrecoverableBlock(t *testing.T) {
	dir := t.TempDir()
	src := tone(20, 3)
	c := manifestFor(t, dir, "primary", "primary", src, 10)
	// Corrupt a byte inside the second block of the only copy.
	buf, _ := os.ReadFile(c.Path)
	buf[44+10*testCh*3+5] ^= 0xff
	os.WriteFile(c.Path, buf, 0o600)
	_, err := Restore(newManifest(c), Options{ChunkSize: 10})
	if err == nil {
		t.Fatal("expected failure")
	}
	if fault.KindOf(err) != fault.KindConflict {
		t.Fatalf("kind=%v want conflict: %v", fault.KindOf(err), err)
	}
	if !strings.Contains(err.Error(), "unrecoverable") {
		t.Fatalf("error should name unrecoverable blocks: %v", err)
	}
}

func TestRestoreConflictingCopies(t *testing.T) {
	dir := t.TempDir()
	a := tone(20, 1)
	b := tone(20, 99) // different content, each digests against its own manifest entry
	ca := manifestFor(t, dir, "primary", "primary", a, 10)
	cb := manifestFor(t, dir, "backup2", "backup", b, 10)
	// Give both copies the same declared range so they compete block by block.
	_, err := Restore(newManifest(ca, cb), Options{ChunkSize: 10})
	if err == nil {
		t.Fatal("expected conflict")
	}
	if fault.KindOf(err) != fault.KindConflict || !strings.Contains(err.Error(), "conflicting") {
		t.Fatalf("want conflict error, got %v", err)
	}
}

func TestWholeFileHashMismatchDisablesCopy(t *testing.T) {
	dir := t.TempDir()
	src := tone(20, 5)
	c := manifestFor(t, dir, "primary", "primary", src, 10)
	c.SHA256 = strings.Repeat("0", 64)
	_, err := Restore(newManifest(c), Options{ChunkSize: 10})
	if err == nil || fault.KindOf(err) != fault.KindConflict {
		t.Fatalf("want conflict from unusable primary, got %v", err)
	}
}

func TestRangeMismatchRejectsCopy(t *testing.T) {
	dir := t.TempDir()
	src := tone(20, 8)
	c := manifestFor(t, dir, "primary", "primary", src, 10)
	c.Range.End = 10 // copy holds more frames than its declared range
	_, err := Restore(newManifest(c), Options{ChunkSize: 10})
	if err == nil {
		t.Fatal("expected range mismatch rejection")
	}
}

func TestAutoChunkSize(t *testing.T) {
	dir := t.TempDir()
	src := tone(40, 2)
	c := manifestFor(t, dir, "primary", "primary", src, 12)
	res, err := Restore(newManifest(c), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Blocks) == 0 || res.Blocks[0].End-res.Blocks[0].Start != 12 {
		t.Fatalf("auto chunk wrong: %+v", res.Blocks)
	}
}
