package fingerprint

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"image"
	"math"
)

// KeyframeSignature reduces a decoded keyframe to a small, stable digest that is
// independent of its position in the archive. The picture is downsampled to a
// fixed 16x16 grid and quantised, so re-encoded copies of the same content hash
// identically while different scenes do not collide.
func KeyframeSignature(img image.Image) string {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return ""
	}
	const grid = 16
	small := make([]byte, grid*grid)
	for gy := 0; gy < grid; gy++ {
		for gx := 0; gx < grid; gx++ {
			// Average the luma over the cell.
			x0 := b.Min.X + gx*w/grid
			x1 := b.Min.X + (gx+1)*w/grid
			y0 := b.Min.Y + gy*h/grid
			y1 := b.Min.Y + (gy+1)*h/grid
			if x1 <= x0 {
				x1 = x0 + 1
			}
			if y1 <= y0 {
				y1 = y0 + 1
			}
			var sum, count float64
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					r, g, bl, _ := img.At(x, y).RGBA()
					sum += 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(bl>>8)
					count++
				}
			}
			// Quantise to 8 luma levels to tolerate codec noise.
			lvl := math.Round(sum / count / 32)
			small[gy*grid+gx] = byte(lvl)
		}
	}
	h256 := sha256.Sum256(small)
	return hex.EncodeToString(h256[:12])
}

// SignatureDigest folds keyframe signatures into a content fingerprint.
func SignatureDigest(sigs []string) string {
	if len(sigs) == 0 {
		return ""
	}
	h := sha256.New()
	h.Write([]byte("content-v1"))
	for _, s := range sigs {
		var n [4]byte
		binary.LittleEndian.PutUint32(n[:], uint32(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	return hex.EncodeToString(h.Sum(nil))
}
