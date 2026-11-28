package sample

import (
	"os"
	"path/filepath"
	"testing"

	"relay/internal/clock"
	"relay/internal/source"
)

func TestGenerateHealthyFrameVerifies(t *testing.T) {
	cfg := DefaultConfig(41, 3, 240)
	a := GenerateFrame(cfg, 0, 5, FaultNone)
	dir := t.TempDir()
	p := filepath.Join(dir, "f.png")
	if err := os.WriteFile(p, a.PNG, 0o644); err != nil {
		t.Fatal(err)
	}
	ev, bc := source.VerifyFile(a.Rec, p)
	if bc != nil || ev == nil {
		t.Fatalf("healthy frame rejected: %+v", bc)
	}
}

func TestFaultInjectionClasses(t *testing.T) {
	cfg := DefaultConfig(41, 3, 240)
	dir := t.TempDir()

	t.Run("truncation at EOF", func(t *testing.T) {
		a := GenerateFrame(cfg, 0, 0, FaultTruncation)
		p := filepath.Join(dir, "trunc.png")
		os.WriteFile(p, a.PNG, 0o644)
		_, bc := source.VerifyFile(a.Rec, p)
		if bc == nil || bc.Kind != clock.KindTruncation {
			t.Fatalf("want truncation, got %+v", bc)
		}
		if bc.Offset != int64(len(a.PNG)) {
			t.Fatalf("EOF offset=%d want %d", bc.Offset, len(a.PNG))
		}
	})

	t.Run("crc field located", func(t *testing.T) {
		a := GenerateFrame(cfg, 0, 1, FaultCRC)
		p := filepath.Join(dir, "crc.png")
		os.WriteFile(p, a.PNG, 0o644)
		_, bc := source.VerifyFile(a.Rec, p)
		if bc == nil || bc.Kind != clock.KindCRC {
			t.Fatalf("want crc, got %+v", bc)
		}
		// CRC field offset for IHDR: 8 sig + 4 len + 4 type + 13 body = 29.
		if bc.Offset != 29 {
			t.Fatalf("crc field offset=%d want 29", bc.Offset)
		}
	})

	t.Run("digest mismatch whole frame", func(t *testing.T) {
		a := GenerateFrame(cfg, 0, 2, FaultDigest)
		p := filepath.Join(dir, "digest.png")
		os.WriteFile(p, a.PNG, 0o644)
		_, bc := source.VerifyFile(a.Rec, p)
		if bc == nil || bc.Kind != clock.KindDigest || !bc.FrameLoc {
			t.Fatalf("want frame-located digest fault, got %+v", bc)
		}
	})
}

func TestWriteMaterializedAndLoad(t *testing.T) {
	cfg := DefaultConfig(7, 2, 4)
	var assets []Asset
	for tr := int64(0); tr < 2; tr++ {
		for s := int64(0); s < cfg.Frames; s++ {
			assets = append(assets, GenerateFrame(cfg, tr, s, FaultNone))
		}
	}
	root := t.TempDir()
	paths, err := WriteMaterialized(root, assets)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("want 2 manifests, got %d", len(paths))
	}
	total := 0
	for _, mp := range paths {
		f, err := os.Open(mp)
		if err != nil {
			t.Fatal(err)
		}
		recs, err := source.LoadManifest(f, root)
		f.Close()
		if err != nil {
			t.Fatalf("manifest %s: %v", mp, err)
		}
		total += len(recs)
	}
	if total != 8 {
		t.Fatalf("want 8 records across tracks, got %d", total)
	}
}

func TestDeterministicFromSeed(t *testing.T) {
	cfg := DefaultConfig(41, 3, 240)
	a1 := GenerateFrame(cfg, 1, 10, FaultNone)
	a2 := GenerateFrame(cfg, 1, 10, FaultNone)
	if a1.Rec.SHA256 != a2.Rec.SHA256 {
		t.Fatal("same seed/frame must produce identical digest")
	}
	cfg2 := DefaultConfig(42, 3, 240)
	a3 := GenerateFrame(cfg2, 1, 10, FaultNone)
	if a1.Rec.SHA256 == a3.Rec.SHA256 {
		t.Fatal("different seed must change content")
	}
}
