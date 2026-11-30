package segment

import (
	"testing"

	"medialine/internal/timeline"
)

func sampleSegment() Segment {
	return Segment{
		TrackID: "v1", ClipID: "c1", Start: 100, End: 300, Source: "src-a",
		Kind: KindClip, Payloads: [][]byte{[]byte("block-1"), []byte("block-2")},
	}
}

func TestHashDeterministicAndSensitive(t *testing.T) {
	a, err := HashSegment(sampleSegment())
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	b, _ := HashSegment(sampleSegment())
	if a.SHA256 != b.SHA256 || len(a.SHA256) != 64 {
		t.Fatalf("哈希不确定或长度异常: %q vs %q", a.SHA256, b.SHA256)
	}
	// 载荷内容变化必须改变摘要。
	tampered := sampleSegment()
	tampered.Payloads[1] = []byte("block-X")
	c, _ := HashSegment(tampered)
	if c.SHA256 == a.SHA256 {
		t.Fatal("载荷被篡改但哈希未变")
	}
	// 长度前缀应区分拼接歧义：["ab"] 与 ["a","b"] 摘要不同。
	s1 := Segment{TrackID: "t", ClipID: "x", Start: 0, End: 1, Source: "s", Payloads: [][]byte{[]byte("ab")}}
	s2 := Segment{TrackID: "t", ClipID: "x", Start: 0, End: 1, Source: "s", Payloads: [][]byte{[]byte("a"), []byte("b")}}
	h1, _ := HashSegment(s1)
	h2, _ := HashSegment(s2)
	if h1.SHA256 == h2.SHA256 {
		t.Fatal("长度前缀未能区分载荷拼接")
	}
}

func TestVerifySet(t *testing.T) {
	segs := []Segment{sampleSegment()}
	want, err := HashSegment(segs[0])
	if err != nil {
		t.Fatal(err)
	}
	matched, mismatch, err := VerifySet(segs, []Hash{want})
	if err != nil || matched != 1 || len(mismatch) != 0 {
		t.Fatalf("核验异常: matched=%d mismatch=%v err=%v", matched, mismatch, err)
	}
	bad := want
	bad.SHA256 = "deadbeef"
	matched, mismatch, _ = VerifySet(segs, []Hash{bad})
	if matched != 0 || len(mismatch) != 1 {
		t.Fatalf("损坏片段应核验失败: matched=%d mismatch=%v", matched, mismatch)
	}
}

func TestRejectsPathTraversalAndBadInput(t *testing.T) {
	bad := sampleSegment()
	bad.Source = "../etc/passwd"
	if _, err := HashSegment(bad); err == nil || timeline.IsInternal(err) {
		t.Fatalf("路径越界应返回输入类错误，得到 %v", err)
	}
	badEnd := sampleSegment()
	badEnd.End = badEnd.Start
	if _, err := HashSegment(badEnd); err == nil || timeline.IsInternal(err) {
		t.Fatalf("非法边界应返回输入类错误，得到 %v", err)
	}
}
