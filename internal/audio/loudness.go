package audio

import "math"

// LoudnessResult is the measured and normalized outcome.
type LoudnessResult struct {
	IntegratedLUFS float64
	TruePeakDBTP   float64
	AppliedGainDB  float64
	Silence        bool
}

const (
	blockLen         = 19200 // 400 ms at 48 kHz
	blockHop         = 4800  // 100 ms
	silenceFloorLUFS = -70.0
)

func kWeighted(in []float64) []float64 {
	return stage2.apply(stage1.apply(in))
}

func (q biquad) apply(in []float64) []float64 {
	out := make([]float64, len(in))
	var w1, w2 float64
	for i, x := range in {
		w0 := x - q.A1*w1 - q.A2*w2
		y := q.B0*w0 + q.B1*w1 + q.B2*w2
		w2, w1 = w1, w0
		out[i] = y
	}
	return out
}

// MeasureIntegrated computes gated integrated loudness in LUFS for stereo
// 48 kHz PCM, following the EBU R128 absolute and relative gates.
func MeasureIntegrated(left, right []float64) (lufs, truePeak float64, silence bool) {
	wl, wr := kWeighted(left), kWeighted(right)
	n := len(wl)
	if n == 0 {
		return math.Inf(-1), math.Inf(-1), true
	}
	var means []float64
	for start := 0; start+blockLen <= n; start += blockHop {
		var s float64
		for i := start; i < start+blockLen; i++ {
			s += wl[i]*wl[i] + wr[i]*wr[i]
		}
		means = append(means, s/float64(2*blockLen))
	}
	if len(means) == 0 {
		var s float64
		for i := range wl {
			s += wl[i]*wl[i] + wr[i]*wr[i]
		}
		means = append(means, s/float64(2*n))
	}
	var gated []float64
	for _, mean := range means {
		if lk := -0.691 + 10*math.Log10(math.Max(mean, 1e-12)); lk >= -70 {
			gated = append(gated, mean)
		}
	}
	if len(gated) == 0 {
		return silenceFloorLUFS, measureTruePeak(left, right), true
	}
	first := meanEnergy(gated)
	relGate := -0.691 + 10*math.Log10(first) - 10
	rel := make([]float64, 0, len(gated))
	for _, mean := range gated {
		if -0.691+10*math.Log10(math.Max(mean, 1e-12)) >= relGate {
			rel = append(rel, mean)
		}
	}
	integrated := -0.691 + 10*math.Log10(meanEnergy(rel))
	return integrated, measureTruePeak(left, right), integrated <= silenceFloorLUFS
}

// measureTruePeak uses 4x linear oversampling and reports dBTP.
func measureTruePeak(left, right []float64) float64 {
	peak := 0.0
	for _, ch := range [][]float64{left, right} {
		for i := 0; i < len(ch)-1; i++ {
			for k := 0; k < 4; k++ {
				t := float64(k) / 4
				v := math.Abs(ch[i] + (ch[i+1]-ch[i])*t)
				if v > peak {
					peak = v
				}
			}
		}
		if len(ch) > 0 {
			if v := math.Abs(ch[len(ch)-1]); v > peak {
				peak = v
			}
		}
	}
	if peak <= 0 {
		return math.Inf(-1)
	}
	return 20 * math.Log10(peak)
}

// Normalize applies target-loudness gain and enforces the true-peak ceiling.
// Silent input is returned untouched with an explicit silence verdict.
func Normalize(left, right []float64, targetLUFS, ceilingDBTP float64) ([]float64, []float64, LoudnessResult) {
	lufs, tp, silence := MeasureIntegrated(left, right)
	res := LoudnessResult{IntegratedLUFS: lufs, TruePeakDBTP: tp, Silence: silence}
	if silence || math.IsInf(lufs, -1) {
		return left, right, res
	}
	gain := gainForTarget(lufs, peakLinear(left, right), targetLUFS, ceilingDBTP)
	res.AppliedGainDB = 20 * math.Log10(gain)
	for i := range left {
		left[i] = clamp(left[i]*gain, -1, 1)
		right[i] = clamp(right[i]*gain, -1, 1)
	}
	res.IntegratedLUFS, res.TruePeakDBTP, _ = MeasureIntegrated(left, right)
	return left, right, res
}

// gainForTarget returns the linear gain that reaches target loudness while
// never driving the linear peak past the true-peak ceiling.
func gainForTarget(measuredLUFS, peakLin, targetLUFS, ceilingDBTP float64) float64 {
	gain := math.Pow(10, (targetLUFS-measuredLUFS)/20)
	ceiling := math.Pow(10, ceilingDBTP/20)
	if peakLin > 0 && peakLin*gain > ceiling {
		gain = ceiling / peakLin
	}
	return gain
}

func peakLinear(left, right []float64) float64 {
	p := 0.0
	for _, ch := range [][]float64{left, right} {
		for _, v := range ch {
			if a := math.Abs(v); a > p {
				p = a
			}
		}
	}
	return p
}

// GainFromLUFS is the streaming counterpart of gainForTarget for callers
// that accumulated loudness via StreamingMeter and a running linear peak.
func GainFromLUFS(measuredLUFS, peakLin, targetLUFS, ceilingDBTP float64, silence bool) float64 {
	if silence {
		return 1
	}
	return gainForTarget(measuredLUFS, peakLin, targetLUFS, ceilingDBTP)
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
