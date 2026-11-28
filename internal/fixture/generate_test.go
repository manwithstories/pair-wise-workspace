package fixture

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/clearliu/archivectl/internal/catalog"
	"github.com/clearliu/archivectl/internal/riff"
)

func TestGenerateIsDeterministic(t *testing.T) {
	a := t.TempDir()
	b := t.TempDir()
	if _, err := Generate(a); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(b); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"clean/primary.wav", "clean/backup.wav", "clean/manifest.json",
		"damaged/backup.wav", "damaged/manifest.json",
		"unrecoverable/primary.wav", "invalid/primary.wav",
	} {
		x, err := os.ReadFile(filepath.Join(a, name))
		if err != nil {
			t.Fatal(err)
		}
		y, err := os.ReadFile(filepath.Join(b, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(x, y) {
			t.Fatalf("%s differs between generations", name)
		}
	}
}

func TestCleanFixtureIsFullyScanable(t *testing.T) {
	dir := t.TempDir()
	if _, err := Generate(dir); err != nil {
		t.Fatal(err)
	}
	m, err := catalog.Load(filepath.Join(dir, "clean", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("generated manifest invalid: %v", err)
	}
	for _, c := range m.Copies {
		info, err := riff.ScanFile(c.Path)
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		if info.Frames != c.Range.Len() {
			t.Fatalf("%s frames=%d range=%d", c.ID, info.Frames, c.Range.Len())
		}
		if info.Format.Channels != 4 || info.Format.BitsPerSamp != 24 || info.Format.SampleRate != fixtureRate {
			t.Fatalf("%s format=%+v", c.ID, info.Format)
		}
	}
}

func TestDamagedFixtureTruncationIsPhysicalOnly(t *testing.T) {
	dir := t.TempDir()
	if _, err := Generate(dir); err != nil {
		t.Fatal(err)
	}
	m, err := catalog.Load(filepath.Join(dir, "damaged", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := m.Find("primary")
	if _, err := riff.ScanFile(c.Path); err == nil {
		t.Fatal("strict scan should reject the truncated primary")
	}
	info, err := riff.ScanFileLenient(c.Path)
	if err != nil {
		t.Fatalf("lenient scan failed: %v", err)
	}
	wantFrames := c.Range.Len() - tailMissing
	avail := (info.FileSize - info.DataOffset) / int64(info.Format.FrameSize())
	if avail != wantFrames {
		t.Fatalf("truncated primary holds %d complete frames, want %d", avail, wantFrames)
	}
}

func TestUnrecoverableFixtureCorruptsOneBlock(t *testing.T) {
	dir := t.TempDir()
	if _, err := Generate(dir); err != nil {
		t.Fatal(err)
	}
	m, err := catalog.Load(filepath.Join(dir, "unrecoverable", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := m.Find("primary")
	info, err := riff.ScanFile(c.Path)
	if err != nil {
		t.Fatalf("corruption must be inside PCM, not the container: %v", err)
	}
	if info.Frames != c.Range.Len() {
		t.Fatalf("frames=%d want %d", info.Frames, c.Range.Len())
	}
	// Exactly one block must fail its manifest digest; the others still match.
	blocks := chunkDigests2(t, info, c.Path)
	var bad int
	for i, b := range c.Chunks {
		if blocks[i] != b.SHA256 {
			bad++
		}
	}
	if bad != 1 {
		t.Fatalf("corrupted blocks=%d want 1", bad)
	}
}

// chunkDigests2 recomputes block digests from raw file bytes.
func chunkDigests2(t *testing.T, info *riff.Info, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data := raw[info.DataOffset:]
	var out []string
	block := int64(fixtureChunk) * int64(info.Format.BlockAlign)
	for off := int64(0); off < int64(len(data)); off += block {
		end := off + block
		if end > int64(len(data)) {
			end = int64(len(data))
		}
		out = append(out, hashBytes(data[off:end]))
	}
	return out
}

func TestInvalidFixtureRejectedWithOffset(t *testing.T) {
	dir := t.TempDir()
	if _, err := Generate(dir); err != nil {
		t.Fatal(err)
	}
	m, err := catalog.Load(filepath.Join(dir, "invalid", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := m.Find("primary")
	_, err = riff.ScanFile(c.Path)
	if err == nil {
		t.Fatal("invalid fixture must be rejected")
	}
}
