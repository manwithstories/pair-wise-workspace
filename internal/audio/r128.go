package audio

import "math"

// K-weighting filter coefficients from BS.1770-4 for 48 kHz. Measurement
// always happens after resampling to 48 kHz, so one coefficient set suffices.
var (
	preB = [3]float64{1.53512485958697, -2.69169618940638, 1.19839281085285}
	preA = [3]float64{1, -1.69065929318241, 0.73248077421585}
	rlbB = [3]float64{1, -2, 1}
	rlbA = [3]float64{1, -1.99004745483398, 0.99007225036621}
)

// biquad is one direct-form-II biquad section.
type biquad struct {
	b, a           [3]float64
	x1, x2, y1, y2 float64
}

func (q *biquad) step(x float64) float64 {
	y := q.b[0]*x + q.b[1]*q.x1 + q.b[2]*q.x2 - q.a[1]*q.y1 - q.a[2]*q.y2
	q.x2, q.x1 = q.x1, x
	q.y2, q.y1 = q.y1, y
	return y
}

// kFilter is the two-section K-weighting filter for one channel.
type kFilter struct{ pre, rlb biquad }

func newKFilter() *kFilter {
	return &kFilter{pre: biquad{b: preB, a: preA}, rlb: biquad{b: rlbB, a: rlbA}}
}

func (f *kFilter) step(x float64) float64 { return f.rlb.step(f.pre.step(x)) }

const (
	blockSize   = 19200 // 400 ms at 48 kHz
	blockStep   = 4800  // 75% overlap
	loudnessOfs = -0.691
)

// IntegratedLoudness measures BS.1770 integrated loudness with absolute and
// relative gating. pcm is interleaved 48 kHz samples; only stereo (and mono,
// duplicated by the caller) channel weights of 1.0 are used. Silence returns
// -inf.
func IntegratedLoudness(pcm []float64, channels int) float64 {
	m := newLoudnessMeter(channels)
	m.push(pcm, channels)
	return gatedLoudness(m.blocks)
}

// loudnessMeter streams K-weighted samples and emits block energies with a
// ring buffer over the trailing 400 ms.
type loudnessMeter struct {
	filters []*kFilter
	ring    []float64 // per-frame summed square, last blockSize frames
	pos     int
	filled  int
	sum     float64
	since   int
	blocks  []float64
}

func newLoudnessMeter(channels int) *loudnessMeter {
	filters := make([]*kFilter, channels)
	for i := range filters {
		filters[i] = newKFilter()
	}
	return &loudnessMeter{filters: filters, ring: make([]float64, blockSize)}
}

func (m *loudnessMeter) push(pcm []float64, channels int) {
	frames := len(pcm) / channels
	for i := 0; i < frames; i++ {
		var e float64
		for ch := 0; ch < channels; ch++ {
			y := m.filters[ch].step(pcm[i*channels+ch])
			e += y * y
		}
		if m.filled == blockSize {
			m.sum -= m.ring[m.pos]
		} else {
			m.filled++
		}
		m.ring[m.pos] = e
		m.sum += e
		m.pos = (m.pos + 1) % blockSize
		m.since++
		if m.filled == blockSize && m.since == blockStep {
			m.since = 0
			m.blocks = append(m.blocks, m.sum/blockSize)
		}
	}
}

// gatedLoudness applies the absolute (-70 LUFS) and relative (-10 LU) gates.
func gatedLoudness(blocks []float64) float64 {
	if len(blocks) == 0 {
		return math.Inf(-1)
	}
	loud := func(e float64) float64 { return loudnessOfs + 10*math.Log10(e) }
	var absSum float64
	var absN int
	for _, e := range blocks {
		if loud(e) > -70 {
			absSum += e
			absN++
		}
	}
	if absN == 0 {
		return math.Inf(-1)
	}
	rel := loud(absSum/float64(absN)) - 10
	var relSum float64
	var relN int
	for _, e := range blocks {
		if l := loud(e); l > -70 && l > rel {
			relSum += e
			relN++
		}
	}
	if relN == 0 {
		return math.Inf(-1)
	}
	return loud(relSum / float64(relN))
}

// TruePeak estimates the inter-sample true peak in dBTP using 4x
// oversampling with a windowed-sinc interpolator.
func TruePeak(pcm []float64, channels int) float64 {
	frames := len(pcm) / channels
	var peak float64
	const taps = 16 // taps per phase
	for ch := 0; ch < channels; ch++ {
		for i := 0; i < frames; i++ {
			if v := math.Abs(pcm[i*channels+ch]); v > peak {
				peak = v
			}
			// Interpolate 3 additional phases between i and i+1.
			for phase := 1; phase < 4; phase++ {
				var acc float64
				for k := -taps/2 + 1; k <= taps/2; k++ {
					j := i + k
					if j < 0 || j >= frames {
						continue
					}
					x := float64(k) - float64(phase)/4
					acc += pcm[j*channels+ch] * sinc(x) * blackman(x, taps/2)
				}
				if v := math.Abs(acc); v > peak {
					peak = v
				}
			}
		}
	}
	if peak == 0 {
		return math.Inf(-1)
	}
	return 20 * math.Log10(peak)
}

func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	x *= math.Pi
	return math.Sin(x) / x
}

func blackman(x, halfWidth float64) float64 {
	n := (x + halfWidth) / (2 * halfWidth)
	if n < 0 || n > 1 {
		return 0
	}
	return 0.42 - 0.5*math.Cos(2*math.Pi*n) + 0.08*math.Cos(4*math.Pi*n)
}
