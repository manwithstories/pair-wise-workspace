package audio

import (
	"math"
	"testing"
)

func TestMeterMatchesBlockMeasure(t *testing.T) {
	n := 48000 * 3
	left := make([]float64, n)
	right := make([]float64, n)
	for i := 0; i < n; i++ {
		v := 0.2 * math.Sin(2*math.Pi*300*float64(i)/48000)
		left[i], right[i] = v, v
	}
	blockLUFS, _, blockSilence := MeasureIntegrated(left, right)
	m := NewStreamingMeter()
	for i := range left {
		m.Push(left[i], right[i])
	}
	streamLUFS, streamSilence := m.LUFS()
	t.Logf("block=%v silence=%v | stream=%v silence=%v",
		blockLUFS, blockSilence, streamLUFS, streamSilence)
	if math.Abs(blockLUFS-streamLUFS) > 0.5 {
		t.Fatalf("loudness mismatch block=%.3f stream=%.3f", blockLUFS, streamLUFS)
	}
}

func TestGainReachesTargetStreaming(t *testing.T) {
	n := 48000 * 3
	l := make([]float32, n)
	r := make([]float32, n)
	m := NewStreamingMeter()
	peak := 0.0
	for i := 0; i < n; i++ {
		v := 0.2 * math.Sin(2*math.Pi*300*float64(i)/48000)
		l[i], r[i] = float32(v), float32(v)
		m.Push(v, v)
		if math.Abs(v) > peak {
			peak = math.Abs(v)
		}
	}
	lufs, silence := m.LUFS()
	gain := GainFromLUFS(lufs, peak, -16, -1, silence)
	out := make([]float64, n)
	for i := range l {
		out[i] = float64(l[i]) * gain
	}
	finalLUFS, _, _ := MeasureIntegrated(out, out)
	t.Logf("input=%v gain=%v final=%v", lufs, gain, finalLUFS)
	if math.Abs(finalLUFS+16) > 1.0 {
		t.Fatalf("final loudness %.3f not near -16", finalLUFS)
	}
}
