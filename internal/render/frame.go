// Package render 使用 imaging 离屏生成确定性帧序列：
// 每帧内容完全由帧号、时间码与活跃事件决定，重复渲染哈希一致。
package render

import (
	"bytes"
	"image"
	"image/color"

	"github.com/disintegration/imaging"

	"archive/internal/index"
)

// Spec 描述一帧的全部渲染输入。
type Spec struct {
	Width    int
	Height   int
	Number   int64    // 帧号
	Timecode string   // 已格式化时间码
	Active   []string // 当前活跃事件文本（每轨一条叠加色带）
}

// Render 离屏渲染一帧，输出 NRGBA 图像。
func Render(s Spec) *image.NRGBA {
	base := uint8((s.Number*7)%56 + 16)
	img := imaging.New(s.Width, s.Height, color.NRGBA{base, base + 8, base + 16, 255})

	// 顶部进度色条：位置由帧号决定。
	barW := s.Width / 3
	x := int(s.Number % int64(s.Width-barW))
	fillRect(img, x, 2, barW, 4, color.NRGBA{200, 180, 60, 255})

	// 每个活跃事件一条底部色带，颜色由文本哈希决定。
	for i, a := range s.Active {
		c := bandColor(a)
		y := s.Height - 8 - i*8
		if y < 10 {
			break
		}
		fillRect(img, 4, y, s.Width-8, 5, c)
	}

	// 帧号与时间码点阵文本。
	drawText(img, 4, 10, 2, "F"+itoa(s.Number), color.NRGBA{240, 240, 240, 255})
	drawText(img, 4, 24, 2, s.Timecode, color.NRGBA{120, 220, 255, 255})
	return img
}

// EncodePNG 将帧编码为 PNG 字节并返回其 SHA-256 摘要。
func EncodePNG(img *image.NRGBA) (data []byte, sum string, err error) {
	var buf bytes.Buffer
	if err := imaging.Encode(&buf, img, imaging.PNG); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), index.DigestBytes(buf.Bytes()), nil
}

func fillRect(img *image.NRGBA, x, y, w, h int, c color.NRGBA) {
	for dy := 0; dy < h; dy++ {
		for dx := 0; dx < w; dx++ {
			px, py := x+dx, y+dy
			if px >= 0 && py >= 0 && px < img.Rect.Dx() && py < img.Rect.Dy() {
				img.SetNRGBA(px, py, c)
			}
		}
	}
}

func bandColor(s string) color.NRGBA {
	var h uint32
	for i := 0; i < len(s); i++ {
		h = h*131 + uint32(s[i])
	}
	return color.NRGBA{uint8(h%160 + 60), uint8(h>>8)%160 + 60, uint8(h>>16)%160 + 60, 255}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// glyphs 为内置 3x5 点阵字体，保证无外部字体依赖、渲染确定。
var glyphs = map[rune][5]uint8{
	'0': {0b111, 0b101, 0b101, 0b101, 0b111},
	'1': {0b010, 0b110, 0b010, 0b010, 0b111},
	'2': {0b111, 0b001, 0b111, 0b100, 0b111},
	'3': {0b111, 0b001, 0b111, 0b001, 0b111},
	'4': {0b101, 0b101, 0b111, 0b001, 0b001},
	'5': {0b111, 0b100, 0b111, 0b001, 0b111},
	'6': {0b111, 0b100, 0b111, 0b101, 0b111},
	'7': {0b111, 0b001, 0b010, 0b010, 0b010},
	'8': {0b111, 0b101, 0b111, 0b101, 0b111},
	'9': {0b111, 0b101, 0b111, 0b001, 0b111},
	':': {0b000, 0b010, 0b000, 0b010, 0b000},
	';': {0b000, 0b010, 0b000, 0b010, 0b100},
	'-': {0b000, 0b000, 0b111, 0b000, 0b000},
	'F': {0b111, 0b100, 0b111, 0b100, 0b100},
	' ': {0b000, 0b000, 0b000, 0b000, 0b000},
}

// drawText 以 scale 倍放大绘制点阵文本；未知字符绘制为空白。
func drawText(img *image.NRGBA, x, y, scale int, s string, c color.NRGBA) {
	cx := x
	for _, r := range s {
		g, ok := glyphs[r]
		if !ok {
			g = glyphs[' ']
		}
		for row := 0; row < 5; row++ {
			for col := 0; col < 3; col++ {
				if g[row]&(1<<(2-col)) != 0 {
					fillRect(img, cx+col*scale, y+row*scale, scale, scale, c)
				}
			}
		}
		cx += 4 * scale
	}
}
