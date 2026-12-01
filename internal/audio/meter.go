package audio

import "math"

// EBU R128 K-weighting biquad coefficients at 48 kHz (libebur128 values).
var (
	stage1 = biquad{B0: 1.53512485958697, B1: -2.69169618940638,
		B2: 1.19839281085285, A1: -1.69065929318241, A2: 0.736008080535230}
	stage2 = biquad{B0: 1.0, B1: -2.0, B2: 1.0,
		A1: -1.99004745483398, A2: 0.990072250366210}
)

type biquad struct {
	B0, B1, B2, A1, A2 float64
}

// filterState is a per-channel streaming biquad (direct form I transposed).
type filterState struct {
	w1, w2 float64
	q      biquad
}

func (s *filterState) process(x float64) float64 {
	w0 := x - s.q.A1*s.w1 - s.q.A2*s.w2
	y := s.q.B0*w0 + s.q.B1*s.w1 + s.q.B2*s.w2
	s.w2, s.w1 = s.w1, w0
	return y
}

// StreamingMeter accumulates EBU R128 gated loudness without holding more
// than the current 400 ms block in memory. Two K-weighting filter chains
// (one per channel) run sample by sample.
type StreamingMeter struct {
	l1, l2, r1, r2 filterState
	blockL, blockR []float64
	blockMeans     []float64
}

// NewStreamingMeter prepares a stereo 48 kHz loudness meter.
func NewStreamingMeter() *StreamingMeter {
	return &StreamingMeter{
		l1: filterState{q: stage1}, l2: filterState{q: stage2},
		r1: filterState{q: stage1}, r2: filterState{q: stage2},
		blockL: make([]float64, 0, blockLen),
		blockR: make([]float64, 0, blockLen),
	}
}

// Push ingests one stereo frame pair.
func (m *StreamingMeter) Push(l, r float64) {
	wl := m.l2.process(m.l1.process(l))
	wr := m.r2.process(m.r1.process(r))
	m.blockL = append(m.blockL, wl)
	m.blockR = append(m.blockR, wr)
	if len(m.blockL) == blockLen {
		var s float64
		for i := range m.blockL {
			s += m.blockL[i]*m.blockL[i] + m.blockR[i]*m.blockR[i]
		}
		m.blockMeans = append(m.blockMeans, s/float64(2*blockLen))
		m.blockL = m.blockL[:0]
		m.blockR = m.blockR[:0]
	}
}

// LUFS returns the gated integrated loudness and whether the input is silent.
func (m *StreamingMeter) LUFS() (lufs float64, silence bool) {
	// Fold a partial trailing block as one shorter measurement.
	if len(m.blockL) > 0 {
		var s float64
		for i := range m.blockL {
			s += m.blockL[i]*m.blockL[i] + m.blockR[i]*m.blockR[i]
		}
		m.blockMeans = append(m.blockMeans, s/float64(2*len(m.blockL)))
		m.blockL = m.blockL[:0]
		m.blockR = m.blockR[:0]
	}
	if len(m.blockMeans) == 0 {
		return silenceFloorLUFS, true
	}
	gated := make([]float64, 0, len(m.blockMeans))
	for _, mean := range m.blockMeans {
		if lk := -0.691 + 10*math.Log10(math.Max(mean, 1e-12)); lk >= -70 {
			gated = append(gated, mean)
		}
	}
	if len(gated) == 0 {
		return silenceFloorLUFS, true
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
	return integrated, integrated <= silenceFloorLUFS
}

func meanEnergy(ms []float64) float64 {
	var s float64
	for _, mean := range ms {
		s += mean
	}
	return s / float64(len(ms))
}

// MeasureFloat32 streams a finished stereo buffer through a fresh meter and
// returns its gated integrated loudness plus silence verdict. It runs in a
// single pass with O(blockLen) working memory, so callers never need a
// float64 copy of the whole timeline just to re-measure after gain.
func MeasureFloat32(left, right []float32) (lufs float64, silence bool) {
	m := NewStreamingMeter()
	n := len(left)
	if len(right) < n {
		n = len(right)
	}
	for i := 0; i < n; i++ {
		m.Push(float64(left[i]), float64(right[i]))
	}
	return m.LUFS()
}
