package video

import (
	"hash/fnv"
	"image"
	"image/color"

	"github.com/disintegration/imaging"
)

// 离屏帧的源尺寸与规范化尺寸。
const (
	frameSrcW = 64
	frameSrcH = 48
	frameDstW = 32
	frameDstH = 24
)

// FrameMeta 是离屏帧处理后提取的图像元数据与确定性指纹。
type FrameMeta struct {
	Width   int
	Height  int
	MeanLum uint8
	// PHash 为 imaging 计算的 16 字节感知哈希，作为帧内容指纹。
	PHash [16]byte
}

// Fingerprint 返回可纳入片段核验的确定性字节序列。
func (m FrameMeta) Fingerprint() []byte {
	out := make([]byte, 0, m.Width+m.Height+1+len(m.PHash)+8)
	out = append(out, byte(m.Width), byte(m.Height), m.MeanLum)
	out = append(out, m.PHash[:]...)
	return out
}

// lcg 为离屏帧像素生成的确定性随机源。
type lcg struct{ state uint64 }

func (r *lcg) next() byte {
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return byte(r.state >> 56)
}

// RenderOffscreenFrame 基于片段身份在离屏缓冲区生成确定性帧，
// 经 imaging 缩放与灰度处理后提取图像元数据和感知哈希。
// 全程不接触外部文件，纯内存处理。
func RenderOffscreenFrame(trackID, clipID string) FrameMeta {
	seed := frameSeed(trackID, clipID)
	rng := &lcg{state: seed}
	img := imaging.New(frameSrcW, frameSrcH, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	for y := 0; y < frameSrcH; y++ {
		for x := 0; x < frameSrcW; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i+0] = rng.next()
			img.Pix[i+1] = rng.next()
			img.Pix[i+2] = rng.next()
			img.Pix[i+3] = 255
		}
	}
	// 离屏规范化：Lanczos 缩放后转灰度。
	scaled := imaging.Resize(img, frameDstW, frameDstH, imaging.Lanczos)
	gray := imaging.Grayscale(scaled)
	return metaFromGray(gray, blockHash(gray))
}

// blockHash 把灰度帧划分为 4×4 块，取每块均值产生 16 字节确定性感知哈希。
func blockHash(gray *image.NRGBA) [16]byte {
	var out [16]byte
	b := gray.Bounds()
	bw := b.Dx() / 4
	bh := b.Dy() / 4
	if bw < 1 || bh < 1 {
		return out
	}
	k := 0
	for by := 0; by < 4; by++ {
		for bx := 0; bx < 4; bx++ {
			var sum, n uint64
			x0 := b.Min.X + bx*bw
			y0 := b.Min.Y + by*bh
			for y := y0; y < y0+bh; y++ {
				for x := x0; x < x0+bw; x++ {
					sum += uint64(gray.Pix[gray.PixOffset(x, y)])
					n++
				}
			}
			if n > 0 {
				out[k] = uint8(sum / n)
			}
			k++
		}
	}
	return out
}

func metaFromGray(gray *image.NRGBA, pHash [16]byte) FrameMeta {
	bounds := gray.Bounds()
	var sum uint64
	var n uint64
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			i := gray.PixOffset(x, y)
			sum += uint64(gray.Pix[i]) // 灰度图 R=G=B
			n++
		}
	}
	mean := uint8(0)
	if n > 0 {
		mean = uint8(sum / n)
	}
	return FrameMeta{
		Width: bounds.Dx(), Height: bounds.Dy(),
		MeanLum: mean, PHash: pHash,
	}
}

// frameSeed 由轨道与剪辑标识派生稳定的帧生成种子。
func frameSeed(trackID, clipID string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(trackID))
	h.Write([]byte{0})
	h.Write([]byte(clipID))
	return h.Sum64()
}

// 保证 image 包被引用（bounds 类型来自 image）。
var _ image.Image
