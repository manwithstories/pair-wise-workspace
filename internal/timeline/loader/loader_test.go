package loader

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"

	"archivecheck/internal/media"
)

func writePNG(t *testing.T, path string, w, h int) (string, int64) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 9, A: 255})
		}
	}
	data, sum, err := media.EncodePNG(img)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return sum, int64(len(data))
}

func TestDiskLoadsAndVerifies(t *testing.T) {
	root := t.TempDir()
	sum, _ := writePNG(t, filepath.Join(root, "v1", "a.png"), 6, 4)
	fr := media.FrameRef{Track: "v1", Sequence: 0, Width: 6, Height: 4,
		SHA256: sum, Source: "v1/a.png"}
	img, err := Disk(root)(fr)
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 6 || img.Bounds().Dy() != 4 {
		t.Fatalf("bounds=%v", img.Bounds())
	}
	fr.SHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := Disk(root)(fr); err == nil {
		t.Fatal("digest mismatch accepted")
	} else if f, _ := media.AsFault(err); f == nil || f.Code != media.FaultHashMismatch {
		t.Fatalf("err=%v", err)
	}
}

func TestDiskRejectsTraversal(t *testing.T) {
	fr := media.FrameRef{Track: "v1", Sequence: 0, Width: 1, Height: 1,
		SHA256: "0000000000000000000000000000000000000000000000000000000000000000",
		Source: "../../etc/passwd"}
	if _, err := Disk(t.TempDir())(fr); err == nil {
		t.Fatal("traversal accepted")
	}
}
