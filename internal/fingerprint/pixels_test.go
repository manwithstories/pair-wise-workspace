package fingerprint

import (
	"image"
	"testing"
)

func solid(w, h int, v uint8) image.Image {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = v
	}
	return img
}

func TestKeyframeSignatureStable(t *testing.T) {
	a := KeyframeSignature(solid(640, 360, 120))
	b := KeyframeSignature(solid(320, 180, 121))
	if a == "" || a != b {
		t.Fatalf("signature not stable across size/scale: %q vs %q", a, b)
	}
}

func TestKeyframeSignatureDistinguishes(t *testing.T) {
	if KeyframeSignature(solid(320, 180, 40)) == KeyframeSignature(solid(320, 180, 200)) {
		t.Fatal("different brightness collided")
	}
}

func TestSignatureDigestOrderSensitiveToSequence(t *testing.T) {
	if SignatureDigest([]string{"a", "b"}) == SignatureDigest([]string{"b", "a"}) {
		t.Fatal("sequence order must affect the digest")
	}
	if SignatureDigest(nil) != "" {
		t.Fatal("empty digest expected")
	}
}
