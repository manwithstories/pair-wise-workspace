package video

import "testing"

func TestRenderOffscreenFrameDeterministic(t *testing.T) {
	a := RenderOffscreenFrame("v-main", "c0")
	b := RenderOffscreenFrame("v-main", "c0")
	if a != b {
		t.Fatal("同片段离屏帧不确定")
	}
	if a.Width != frameDstW || a.Height != frameDstH {
		t.Fatalf("规范化尺寸错误: %dx%d", a.Width, a.Height)
	}
	if len(a.Fingerprint()) == 0 {
		t.Fatal("指纹为空")
	}
	// 不同片段应产生不同感知指纹（极小概率碰撞，断言 PHash 不全等）。
	c := RenderOffscreenFrame("v-main", "c1")
	if a.PHash == c.PHash {
		t.Fatal("不同片段帧指纹不应完全相同")
	}
}

func TestBlockHashCoversAllCells(t *testing.T) {
	img := RenderOffscreenFrame("t", "x")
	zero := 0
	for _, v := range img.PHash {
		if v == 0 {
			zero++
		}
	}
	if zero == len(img.PHash) {
		t.Fatal("块哈希全部为零，疑似未覆盖帧区域")
	}
}
