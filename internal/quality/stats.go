// Package quality computes delivery statistics: bitrate against target, PCM
// level and clipping, A/V sync percentiles and manifest alignment error.
package quality

import (
	"math"
	"sort"
)

// Bitrate returns bits per second for payloadBytes delivered over durNs.
func Bitrate(payloadBytes int64, durNs int64) float64 {
	if durNs <= 0 {
		return 0
	}
	return float64(payloadBytes) * 8 * 1e9 / float64(durNs)
}

// DeltaPct returns the percentage deviation of actual from target.
func DeltaPct(actual, target float64) float64 {
	if target == 0 {
		return 0
	}
	return (actual - target) / target * 100
}

// PCM16Stats returns RMS level in dBFS and the clipping percentage over the
// given interleaved PCM16 samples. Full scale is 32767.
func PCM16Stats(samples []int16) (rmsDBFS, clipPct float64) {
	if len(samples) == 0 {
		return -120, 0
	}
	var sum float64
	var clipped int
	for _, s := range samples {
		v := float64(s)
		sum += v * v
		if s == 32767 || s == -32768 {
			clipped++
		}
	}
	rms := math.Sqrt(sum / float64(len(samples)))
	if rms < 1 {
		return -120, 0
	}
	return 20 * math.Log10(rms/32767), 100 * float64(clipped) / float64(len(samples))
}

// Percentile returns the nearest-rank p-percentile of vals (p in [0,100]).
func Percentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	rank := int(math.Ceil(p / 100 * float64(len(s))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(s) {
		rank = len(s)
	}
	return s[rank-1]
}

// SyncP95Ms returns the P95 of absolute A/V offset in milliseconds. diffsNs
// holds per-frame audio-minus-video presentation offsets in nanoseconds.
func SyncP95Ms(diffsNs []int64) float64 {
	vals := make([]float64, len(diffsNs))
	for i, d := range diffsNs {
		if d < 0 {
			d = -d
		}
		vals[i] = float64(d) / 1e6
	}
	return Percentile(vals, 95)
}

// AlignMaxMs returns the largest absolute alignment error in milliseconds.
func AlignMaxMs(errsNs []int64) float64 {
	var max int64
	for _, e := range errsNs {
		if e < 0 {
			e = -e
		}
		if e > max {
			max = e
		}
	}
	return float64(max) / 1e6
}
