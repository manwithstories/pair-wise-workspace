package audio

import "mediad/internal/fault"

// Resampler converts planar float audio from any source rate to the fixed
// 48 kHz master rate with deterministic linear interpolation. The phase
// accumulator is rational, so repeated runs produce identical samples and
// the realized length always equals the requested target length exactly.
type Resampler struct {
	srcRate int
	dstRate int
	phase   int64 // sub-sample phase in units of srcRate
}

// NewResampler builds a resampler for one source rate.
func NewResampler(srcRate int) (*Resampler, error) {
	if srcRate <= 0 {
		return nil, fault.New(fault.KindIllegalTimestamp, fault.PhaseAudio,
			"non-positive source sample rate")
	}
	return &Resampler{srcRate: srcRate, dstRate: 48000}, nil
}

// Reset returns the resampler to its initial phase. Used when replaying a
// source from the beginning during transaction recovery.
func (r *Resampler) Reset() { r.phase = 0 }

// Process converts src (one channel, srcRate samples) into exactly dstLen
// 48 kHz samples by linear interpolation between input samples.
func (r *Resampler) Process(src []float64, dstLen int) []float64 {
	if r.srcRate == r.dstRate {
		out := make([]float64, dstLen)
		copy(out, src)
		for i := len(src); i < dstLen; i++ { // pad if source is short
			out[i] = 0
		}
		return out
	}
	out := make([]float64, dstLen)
	n := int64(len(src))
	for i := 0; i < dstLen; i++ {
		// Input position of output sample i: i*srcRate/dstRate.
		pos := (int64(i)*int64(r.srcRate) + r.phase) / int64(r.dstRate)
		frac := ((int64(i)*int64(r.srcRate) + r.phase) % int64(r.dstRate))
		var v float64
		switch {
		case pos >= n:
			v = 0 // source truncated: deterministic silence tail
		case pos+1 >= n:
			v = src[pos]
		default:
			a := src[pos]
			b := src[pos+1]
			v = a + (b-a)*float64(frac)/float64(r.dstRate)
		}
		out[i] = v
	}
	return out
}

// ExpectedDstLen is the exact master-sample count for srcLen input samples.
func (r *Resampler) ExpectedDstLen(srcLen int) int {
	if r.srcRate == r.dstRate {
		return srcLen
	}
	return int(int64(srcLen) * int64(r.dstRate) / int64(r.srcRate))
}

// LayoutToStereo maps arbitrary planar source channels onto stereo:
//   - 0 channels -> digital silence (explicit missing/empty result);
//   - 1 channel  -> duplicated to L and R;
//   - 2 channels -> passed through;
//   - >2 channels -> Lo/Ro downmix (L, R; center split; surrounds folded).
func LayoutToStereo(planar [][]float64) (left, right []float64) {
	frames := 0
	for _, ch := range planar {
		if len(ch) > frames {
			frames = len(ch)
		}
	}
	left = make([]float64, frames)
	right = make([]float64, frames)
	switch len(planar) {
	case 0:
		return left, right
	case 1:
		copy(left, planar[0])
		copy(right, planar[0])
	case 2:
		copy(left, planar[0])
		copy(right, planar[1])
	default:
		for i := 0; i < frames; i++ {
			l, r := planar[0][i], planar[1][i]
			if len(planar) > 2 { // center
				l += 0.7071 * planar[2][i]
				r += 0.7071 * planar[2][i]
			}
			if len(planar) > 4 { // surrounds
				l += 0.5 * planar[4][i]
				r += 0.5 * planar[4][i]
			}
			left[i], right[i] = l, r
		}
	}
	return left, right
}
