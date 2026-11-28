package sequence

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"archivecheck/internal/adapter"
	"archivecheck/internal/media"
)

func smallPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 7), uint8(y * 11), c.B, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildBundle(t *testing.T, root string, files map[string][]byte, records []map[string]any, head map[string]any) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var b strings.Builder
	hb, _ := json.Marshal(head)
	b.Write(hb)
	b.WriteByte('\n')
	for _, r := range records {
		rb, _ := json.Marshal(r)
		b.Write(rb)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(root, "manifest.jsonl"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func baseHead() map[string]any {
	return map[string]any{"version": Version, "track": "v1", "ticks_per_second": 24, "width": 8, "height": 6}
}

func TestV1DecodesAndLoads(t *testing.T) {
	root := t.TempDir()
	pngA := smallPNG(t, 8, 6, color.RGBA{B: 200})
	jpgA := func() []byte {
		img := image.NewRGBA(image.Rect(0, 0, 8, 6))
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, nil); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}()
	recs := []map[string]any{
		{"sequence": 0, "timestamp": 0, "sha256": media.SHA256Bytes(pngA), "source": "v1/a.png"},
		{"sequence": 1, "timestamp": 1, "sha256": media.SHA256Bytes(jpgA), "source": "v1/b.jpg"},
	}
	buildBundle(t, root, map[string][]byte{"v1/a.png": pngA, "v1/b.jpg": jpgA}, recs, baseHead())

	reg := adapter.NewRegistry()
	if err := Register(reg); err != nil {
		t.Fatal(err)
	}
	m, err := OpenManifest(root, "manifest.jsonl", reg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if len(m.Frames) != 2 || m.Frames[1].TimestampNs != 41_666_666 {
		t.Fatalf("frames=%+v", m.Frames)
	}
	for _, fr := range m.Frames {
		img, err := LoadFrame(root, fr)
		if err != nil {
			t.Fatalf("load %s: %v", fr.Source, err)
		}
		if img.Bounds().Dx() != 8 || img.Bounds().Dy() != 6 {
			t.Fatalf("bad bounds %v", img.Bounds())
		}
	}
}

func TestV1FaultsPropagate(t *testing.T) {
	pngA := smallPNG(t, 8, 6, color.RGBA{B: 1})
	cases := []struct {
		name string
		recs []map[string]any
		mut  func(map[string]any)
		code media.FaultCode
		want string
	}{
		{
			name: "duplicate sequence",
			recs: []map[string]any{
				{"sequence": 0, "timestamp": 0, "sha256": media.SHA256Bytes(pngA), "source": "v1/a.png"},
				{"sequence": 0, "timestamp": 1, "sha256": media.SHA256Bytes(pngA), "source": "v1/a.png"},
			},
			code: media.FaultDuplicateSequence,
		},
		{
			name: "traversal",
			recs: []map[string]any{
				{"sequence": 0, "timestamp": 0, "sha256": media.SHA256Bytes(pngA), "source": "../a.png"},
			},
			code: media.FaultUnsafePath,
		},
		{
			name: "bad hash",
			recs: []map[string]any{
				{"sequence": 0, "timestamp": 0, "sha256": "nope", "source": "v1/a.png"},
			},
			code: media.FaultHashMismatch,
		},
		{
			name: "timebase overflow",
			recs: []map[string]any{
				{"sequence": 0, "timestamp": int64(1) << 62, "sha256": media.SHA256Bytes(pngA), "source": "v1/a.png"},
			},
			code: media.FaultTimebaseOverflow,
		},
		{
			name: "wrong version",
			mut:  func(h map[string]any) { h["version"] = "sequence/v9" },
			recs: []map[string]any{
				{"sequence": 0, "timestamp": 0, "sha256": media.SHA256Bytes(pngA), "source": "v1/a.png"},
			},
			code: media.FaultUnknownVersion,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			head := baseHead()
			if c.mut != nil {
				c.mut(head)
			}
			buildBundle(t, root, map[string][]byte{"v1/a.png": pngA}, c.recs, head)
			reg := adapter.NewRegistry()
			_ = Register(reg)
			_, err := OpenManifest(root, "manifest.jsonl", reg)
			f, ok := media.AsFault(err)
			if !ok || f.Code != c.code {
				t.Fatalf("want %s got %v", c.code, err)
			}
			if f.Stage != media.StageAdapter {
				t.Fatalf("stage=%s", f.Stage)
			}
			if f.Track != "v1" && c.code != media.FaultUnknownVersion {
				t.Fatalf("missing track context: %v", err)
			}
		})
	}
}

func TestV1DuplicateTimestampPassesAdapter(t *testing.T) {
	// Duplicate timestamps are a timeline concern: the adapter must decode
	// them so the timeline can report the clip context.
	pngA := smallPNG(t, 8, 6, color.RGBA{B: 1})
	root := t.TempDir()
	buildBundle(t, root, map[string][]byte{"v1/a.png": pngA}, []map[string]any{
		{"sequence": 0, "timestamp": 5, "sha256": media.SHA256Bytes(pngA), "source": "v1/a.png"},
		{"sequence": 1, "timestamp": 5, "sha256": media.SHA256Bytes(pngA), "source": "v1/a.png"},
	}, baseHead())
	reg := adapter.NewRegistry()
	_ = Register(reg)
	m, err := OpenManifest(root, "manifest.jsonl", reg)
	if err != nil {
		t.Fatalf("adapter should defer timestamp ordering: %v", err)
	}
	if len(m.Frames) != 2 || m.Frames[0].TimestampNs != m.Frames[1].TimestampNs {
		t.Fatalf("frames=%+v", m.Frames)
	}
}

func TestV1TruncatedImage(t *testing.T) {
	pngA := smallPNG(t, 8, 6, color.RGBA{B: 1})
	root := t.TempDir()
	short := pngA[:len(pngA)/2]
	if err := os.MkdirAll(filepath.Join(root, "v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "v1", "t.png"), short, 0o644); err != nil {
		t.Fatal(err)
	}
	// Digest matches the short bytes, so the failure is specifically decode.
	fr := media.FrameRef{Track: "v1", Sequence: 0, Width: 8, Height: 6,
		SHA256: media.SHA256Bytes(short), Source: "v1/t.png"}
	_, err := LoadFrame(root, fr)
	f, ok := media.AsFault(err)
	if !ok || f.Code != media.FaultTruncatedImage || !f.Recoverable {
		t.Fatalf("want truncated_image got %v", err)
	}
	if !strings.Contains(err.Error(), "track=v1") || !strings.Contains(err.Error(), "frame=0") {
		t.Fatalf("fault lacks context: %v", err)
	}
}

func TestV1HashMismatchOnLoad(t *testing.T) {
	pngA := smallPNG(t, 8, 6, color.RGBA{B: 1})
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "v1", "a.png"), pngA, 0o644); err != nil {
		t.Fatal(err)
	}
	fr := media.FrameRef{Track: "v1", Sequence: 3, TimestampNs: 99, Width: 8, Height: 6,
		SHA256: strings.Repeat("0", 64), Source: "v1/a.png"}
	_, err := LoadFrame(root, fr)
	f, ok := media.AsFault(err)
	if !ok || f.Code != media.FaultHashMismatch || !f.Recoverable {
		t.Fatalf("want recoverable hash mismatch got %v", err)
	}
	if !f.Span.Set || f.Span.StartNs != 99 {
		t.Fatalf("span=%+v", f.Span)
	}
}

func TestV1DimensionMismatch(t *testing.T) {
	pngA := smallPNG(t, 8, 6, color.RGBA{B: 1})
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "v1"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "v1", "a.png"), pngA, 0o644)
	fr := media.FrameRef{Track: "v1", Sequence: 0, Width: 9, Height: 6,
		SHA256: media.SHA256Bytes(pngA), Source: "v1/a.png"}
	_, err := LoadFrame(root, fr)
	f, _ := media.AsFault(err)
	if f == nil || f.Code != media.FaultDimensionMismatch {
		t.Fatalf("want dimension mismatch got %v", err)
	}
}
