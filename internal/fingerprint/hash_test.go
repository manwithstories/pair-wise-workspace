package fingerprint

import (
	"math"
	"testing"
)

func params() Params {
	return Params{TargetBitrate: 1_200_000, AudioCodec: "opus", VideoCodec: "h264", SegmentMaxMS: 6000, ThresholdDBFS: -45}
}

func feed(a *AudioAccumulator, n int, f func(i int) float32) {
	buf := make([]float32, n*2)
	for i := 0; i < n; i++ {
		buf[i*2] = f(i)
		buf[i*2+1] = f(i)
	}
	a.Add(buf)
}

func TestAudioDigestStableAcrossFeeding(t *testing.T) {
	sig := func(i int) float32 { return float32(0.3 * math.Sin(float64(i)*0.05)) }
	a1 := NewAudioAccumulator(48000, 2)
	feed(a1, 48000, sig)
	a2 := NewAudioAccumulator(48000, 2)
	for k := 0; k < 10; k++ {
		feed(a2, 4800, func(i int) float32 { return sig(k*4800 + i) })
	}
	if a1.Digest() != a2.Digest() {
		t.Fatal("chunking changed the audio fingerprint")
	}
}

func TestAudioDigestDistinguishesContent(t *testing.T) {
	a := NewAudioAccumulator(48000, 2)
	feed(a, 48000, func(i int) float32 { return float32(0.3 * math.Sin(float64(i)*0.05)) })
	b := NewAudioAccumulator(48000, 2)
	feed(b, 48000, func(i int) float32 { return float32(0.2 * math.Sin(float64(i)*0.07)) })
	if a.Digest() == b.Digest() {
		t.Fatal("different content hashed equal")
	}
}

func TestSilenceNoiseCanonicalised(t *testing.T) {
	a := NewAudioAccumulator(48000, 2)
	feed(a, 48000, func(i int) float32 { return 0 })
	b := NewAudioAccumulator(48000, 2)
	feed(b, 48000, func(i int) float32 { return 1e-6 })
	if a.Digest() != b.Digest() {
		t.Fatal("near-silence should canonicalise to zero")
	}
}

func TestVideoDigest(t *testing.T) {
	d1 := KeyframeDigest(0, []byte("one"))
	d2 := KeyframeDigest(1, []byte("two"))
	orderA := DigestVideo([]VideoDigest{d1, d2})
	orderB := DigestVideo([]VideoDigest{d2, d1})
	if orderA != orderB {
		t.Fatal("digest must be order independent")
	}
	if orderA == DigestVideo([]VideoDigest{d1}) {
		t.Fatal("different keyframe sets collided")
	}
}

func TestDedupeCollapsesButKeepsSources(t *testing.T) {
	d := NewDeduper()
	fp := New("a", "v", params())
	if idx, ok := d.Classify(fp, SourceRange{Product: 0, FirstRecv: 1, LastRecv: 10}); !ok || idx != 0 {
		t.Fatalf("first = %d %t", idx, ok)
	}
	if idx, ok := d.Classify(fp, SourceRange{Product: 3, FirstRecv: 50, LastRecv: 60}); ok || idx != 0 {
		t.Fatalf("dup = %d %t", idx, ok)
	}
	if d.Duplicates() != 1 || len(d.Sources()) != 1 {
		t.Fatalf("dups=%d sources=%d", d.Duplicates(), len(d.Sources()))
	}
	if d.Sources()[0].FirstRecv != 50 {
		t.Fatal("source range lost")
	}
}

func TestParamScopeSeparatesFingerprints(t *testing.T) {
	p2 := params()
	p2.TargetBitrate = 900_000
	if New("a", "v", params()).Value == New("a", "v", p2).Value {
		t.Fatal("different parameters must not deduplicate")
	}
}
