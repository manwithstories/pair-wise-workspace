package audio

import (
	"math"
	"testing"
)

func TestResamplerExactLength(t *testing.T) {
	r, err := NewResampler(44100)
	if err != nil {
		t.Fatal(err)
	}
	src := make([]float64, 44100) // 1 second
	for i := range src {
		src[i] = math.Sin(2 * math.Pi * 440 * float64(i) / 44100)
	}
	dst := r.Process(src, 48000)
	if len(dst) != 48000 {
		t.Fatalf("dst len %d want 48000", len(dst))
	}
	// Determinism: a second identical pass yields the same bytes.
	r2, _ := NewResampler(44100)
	dst2 := r2.Process(src, 48000)
	for i := range dst {
		if dst[i] != dst2[i] {
			t.Fatalf("resampler non-deterministic at %d", i)
		}
	}
}

func TestResamplerPassthroughAt48k(t *testing.T) {
	r, _ := NewResampler(48000)
	src := []float64{0.1, -0.2, 0.3}
	dst := r.Process(src, 3)
	if len(dst) != 3 || dst[1] != -0.2 {
		t.Fatalf("passthrough mismatch: %v", dst)
	}
}

func TestLayoutMonoToStereo(t *testing.T) {
	mono := [][]float64{{0.5, -0.5}}
	l, r := LayoutToStereo(mono)
	if len(l) != 2 || len(r) != 2 {
		t.Fatal("length mismatch")
	}
	for i := range l {
		if l[i] != r[i] || l[i] != mono[0][i] {
			t.Fatal("mono must duplicate to L and R")
		}
	}
}

func TestLayoutEmptyIsSilence(t *testing.T) {
	l, r := LayoutToStereo(nil)
	if len(l) != 0 || len(r) != 0 {
		t.Fatal("empty layout must be empty, not a crash")
	}
}

func TestSilenceExplicitVerdict(t *testing.T) {
	n := 48000
	left := make([]float64, n)
	right := make([]float64, n)
	_, _, silence := MeasureIntegrated(left, right)
	if !silence {
		t.Fatal("zero PCM must be reported as silence")
	}
	l2, r2, res := Normalize(left, right, -16, -1)
	if !res.Silence {
		t.Fatal("normalize must preserve the silence verdict")
	}
	for i := range l2 {
		if l2[i] != 0 || r2[i] != 0 {
			t.Fatal("silence must not be amplified")
		}
	}
}

func TestNormalizeHitsTargetLoudness(t *testing.T) {
	n := 48000 * 3
	left := make([]float64, n)
	right := make([]float64, n)
	for i := 0; i < n; i++ {
		v := 0.2 * math.Sin(2*math.Pi*300*float64(i)/48000)
		left[i], right[i] = v, v
	}
	l, r, res := Normalize(left, right, -16, -1)
	if res.Silence {
		t.Fatal("tone is not silence")
	}
	if math.Abs(res.IntegratedLUFS+16) > 1.0 {
		t.Fatalf("integrated %f not near -16 LUFS", res.IntegratedLUFS)
	}
	if res.TruePeakDBTP > -1.0+0.5 {
		t.Fatalf("true peak %f exceeds ceiling", res.TruePeakDBTP)
	}
	_ = l
	_ = r
}
