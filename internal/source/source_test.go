package source

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"relay/internal/clock"
)

func makePNG(t *testing.T, w, h int, seed byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: seed + byte(x), G: byte(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func baseRec(track string, seq, pts int64, data []byte) FrameRecord {
	sum := sha256.Sum256(data)
	return FrameRecord{
		Node: "edge-1", Track: track, Seq: seq, PTS: pts,
		Timebase: clock.Rate{Num: 25, Den: 1},
		Width:    4, Height: 4, Path: "f.png",
		SHA256: hex.EncodeToString(sum[:]),
	}
}

func TestLoadManifestHappyPath(t *testing.T) {
	data := makePNG(t, 4, 4, 1)
	rec := baseRec("main", 0, 0, data)
	jsonl := mustJSONL(t, rec)
	got, err := LoadManifest(strings.NewReader(jsonl), "/tmp/frames")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(got) != 1 || got[0].Seq != 0 {
		t.Fatalf("unexpected records: %+v", got)
	}
}

func TestLoadManifestRejects(t *testing.T) {
	data := makePNG(t, 4, 4, 1)
	good := baseRec("main", 0, 0, data)

	t.Run("path escape", func(t *testing.T) {
		bad := good
		bad.Path = "../escape.png"
		_, err := LoadManifest(strings.NewReader(mustJSONL(t, bad)), "/tmp/frames")
		ce, ok := clock.AsError(err)
		if !ok || ce.Kind != clock.KindPath || !clock.Hard(ce.Kind) {
			t.Fatalf("want hard path error, got %v", err)
		}
	})
	t.Run("absolute path", func(t *testing.T) {
		bad := good
		bad.Path = "/etc/passwd"
		_, err := LoadManifest(strings.NewReader(mustJSONL(t, bad)), "/tmp/frames")
		if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindPath {
			t.Fatalf("want path error, got %v", err)
		}
	})
	t.Run("oversized", func(t *testing.T) {
		bad := good
		bad.Width = MaxDimension + 1
		_, err := LoadManifest(strings.NewReader(mustJSONL(t, bad)), "/tmp/frames")
		if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindSize {
			t.Fatalf("want size error, got %v", err)
		}
	})
	t.Run("bad digest field", func(t *testing.T) {
		bad := good
		bad.SHA256 = "zz"
		_, err := LoadManifest(strings.NewReader(mustJSONL(t, bad)), "/tmp/frames")
		if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindDigest {
			t.Fatalf("want digest-format error, got %v", err)
		}
	})
	t.Run("invalid timebase", func(t *testing.T) {
		bad := good
		bad.Timebase = clock.Rate{Num: 0, Den: 1}
		_, err := LoadManifest(strings.NewReader(mustJSONL(t, bad)), "/tmp/frames")
		if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindTimebase {
			t.Fatalf("want timebase error, got %v", err)
		}
	})
}

func TestLoadManifestDuplicateAndOrder(t *testing.T) {
	data := makePNG(t, 4, 4, 1)
	r0 := baseRec("main", 0, 0, data)
	r1 := baseRec("main", 1, 1, data)

	t.Run("dup different digest", func(t *testing.T) {
		bad := r1
		bad.Seq = 0
		bad.SHA256 = strings.Repeat("a", 64)
		_, err := LoadManifest(strings.NewReader(mustJSONL(t, r0, bad)), "/tmp/frames")
		if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindDuplicate {
			t.Fatalf("want duplicate_digest, got %v", err)
		}
	})
	t.Run("dup identical digest still rejected", func(t *testing.T) {
		dup := r0
		_, err := LoadManifest(strings.NewReader(mustJSONL(t, r0, dup)), "/tmp/frames")
		if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindDuplicate {
			t.Fatalf("identical duplicate must also be rejected, got %v", err)
		}
	})
	t.Run("non monotonic pts", func(t *testing.T) {
		back := r1
		back.PTS = 0
		_, err := LoadManifest(strings.NewReader(mustJSONL(t, r0, back)), "/tmp/frames")
		if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindOrder || ce.Ref.Seq != 1 {
			t.Fatalf("want order error on seq 1, got %v", err)
		}
	})
	t.Run("separate tracks keep independent order", func(t *testing.T) {
		other := r1
		other.Track = "backup"
		if _, err := LoadManifest(strings.NewReader(mustJSONL(t, r0, other)), "/tmp/frames"); err != nil {
			t.Fatalf("independent tracks: %v", err)
		}
	})
}

func TestVerifyFileAllFaultClasses(t *testing.T) {
	dir := t.TempDir()
	data := makePNG(t, 4, 4, 7)
	rec := baseRec("main", 3, 30, data)

	t.Run("valid frame", func(t *testing.T) {
		p := filepath.Join(dir, "ok.png")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		ev, bc := VerifyFile(rec, p)
		if bc != nil || ev == nil {
			t.Fatalf("valid frame rejected: %+v", bc)
		}
	})

	t.Run("truncated located at EOF", func(t *testing.T) {
		cut := data[:len(data)-9]
		p := filepath.Join(dir, "trunc.png")
		os.WriteFile(p, cut, 0o644)
		badRec := rec
		sum := sha256.Sum256(cut)
		badRec.SHA256 = hex.EncodeToString(sum[:]) // digest matches so we reach chunk walk
		_, bc := VerifyFile(badRec, p)
		if bc == nil || bc.Kind != clock.KindTruncation {
			t.Fatalf("want truncation bad case, got %+v", bc)
		}
		if bc.Offset != int64(len(cut)) {
			t.Fatalf("trunc offset=%d want EOF %d", bc.Offset, len(cut))
		}
	})

	t.Run("crc corruption located at CRC field", func(t *testing.T) {
		corrupt := append([]byte{}, data...)
		// First chunk after signature is IHDR; flip its first body byte
		// (high byte of width) so the stored CRC no longer matches.
		corrupt[len(pngSig)+4+4] ^= 0xFF
		p := filepath.Join(dir, "crc.png")
		os.WriteFile(p, corrupt, 0o644)
		badRec := rec
		sum := sha256.Sum256(corrupt)
		badRec.SHA256 = hex.EncodeToString(sum[:])
		_, bc := VerifyFile(badRec, p)
		if bc == nil || bc.Kind != clock.KindCRC {
			t.Fatalf("want crc bad case, got %+v", bc)
		}
		// CRC field sits after the 13-byte IHDR body.
		want := int64(len(pngSig) + 4 + 4 + 13)
		if bc.Offset != want {
			t.Fatalf("crc offset=%d want %d", bc.Offset, want)
		}
	})

	t.Run("manifest digest mismatch whole-frame", func(t *testing.T) {
		p := filepath.Join(dir, "digest.png")
		os.WriteFile(p, data, 0o644)
		badRec := rec
		badRec.SHA256 = strings.Repeat("0", 64)
		_, bc := VerifyFile(badRec, p)
		if bc == nil || bc.Kind != clock.KindDigest || !bc.FrameLoc {
			t.Fatalf("want frame-located digest bad case, got %+v", bc)
		}
		if bc.Offset != int64(len(data)) {
			t.Fatalf("digest error offset=%d want whole-frame len %d", bc.Offset, len(data))
		}
	})

	t.Run("dimension mismatch", func(t *testing.T) {
		p := filepath.Join(dir, "dim.png")
		os.WriteFile(p, data, 0o644)
		badRec := rec
		badRec.Width = 8
		_, bc := VerifyFile(badRec, p)
		if bc == nil || bc.Kind != clock.KindSize {
			t.Fatalf("want size bad case, got %+v", bc)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		_, bc := VerifyFile(rec, filepath.Join(dir, "nope.png"))
		if bc == nil || bc.Kind != clock.KindMissing {
			t.Fatalf("want missing bad case, got %+v", bc)
		}
	})
}

func mustJSONL(t *testing.T, recs ...FrameRecord) string {
	t.Helper()
	var b strings.Builder
	for _, rec := range recs {
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}
