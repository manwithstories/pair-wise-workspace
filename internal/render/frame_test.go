package render

import (
	"bytes"
	"testing"
)

func TestRenderDeterministic(t *testing.T) {
	spec := Spec{Width: 160, Height: 90, Number: 42, Timecode: "00:00:01;12", Active: []string{"cue-a", "cue-b"}}
	_, sum1, err := EncodePNG(Render(spec))
	if err != nil {
		t.Fatal(err)
	}
	_, sum2, err := EncodePNG(Render(spec))
	if err != nil {
		t.Fatal(err)
	}
	if sum1 != sum2 {
		t.Fatalf("重复渲染哈希应一致: %s != %s", sum1, sum2)
	}
}

func TestRenderDependsOnSpec(t *testing.T) {
	base := Spec{Width: 160, Height: 90, Number: 1, Timecode: "00:00:00;01"}
	_, s1, _ := EncodePNG(Render(base))

	other := base
	other.Number = 2
	_, s2, _ := EncodePNG(Render(other))
	if s1 == s2 {
		t.Fatal("帧号变化应改变哈希")
	}

	other = base
	other.Active = []string{"x"}
	_, s3, _ := EncodePNG(Render(other))
	if s1 == s3 {
		t.Fatal("活跃事件变化应改变哈希")
	}
}

func TestEncodePNGValid(t *testing.T) {
	data, sum, err := EncodePNG(Render(Spec{Width: 64, Height: 36, Number: 0, Timecode: "00:00:00;00"}))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("\x89PNG")) {
		t.Fatal("应输出 PNG")
	}
	if len(sum) != 64 {
		t.Fatalf("SHA-256 hex 长度: %d", len(sum))
	}
}
