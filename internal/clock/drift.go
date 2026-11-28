package clock

// Sample pairs a node monotonic clock reading (nanoseconds) with the
// program-time offset observed at that moment.
type Sample struct {
	NodeClock int64
	Program   Rational
}

// DriftEstimator tracks the relation between a node's monotonic clock and
// program time over a bounded sliding window. Jumps beyond the threshold are
// recorded as discontinuities carrying their source (node, track, offset,
// code) and the estimator re-anchors at the new sample. Memory is bounded by
// the window size.
type DriftEstimator struct {
	node      string
	track     string
	window    int
	threshold Rational
	nominal   Rational // program seconds per node tick

	samples         []Sample // sliding window, len <= window
	anchor          Sample
	rate            Rational // estimated program seconds per node tick
	anchored        bool
	Reanchors       int
	Discontinuities []Error
}

// NewDriftEstimator builds an estimator. window bounds the sliding window,
// threshold is the maximum allowed prediction deviation in program seconds,
// and nodeTicksPerSecond converts node clock ticks to seconds (1e9 for ns).
func NewDriftEstimator(node, track string, window int, threshold Rational, nodeTicksPerSecond int64) *DriftEstimator {
	if window < 2 {
		window = 2
	}
	nominal := R(1, nodeTicksPerSecond)
	return &DriftEstimator{
		node:      node,
		track:     track,
		window:    window,
		threshold: threshold,
		nominal:   nominal,
		rate:      nominal,
	}
}

// Observe feeds one sample. It returns true when the sample deviates from the
// prediction by more than the threshold: a discontinuity is recorded with its
// source and the estimator re-anchors on the sample.
func (d *DriftEstimator) Observe(s Sample) bool {
	if len(d.samples) == 0 {
		d.reanchor(s)
		return false
	}
	elapsed := R(s.NodeClock-d.anchor.NodeClock, 1)
	predicted := d.anchor.Program.Add(elapsed.Mul(d.rate))
	dev := s.Program.Sub(predicted).Abs()
	if dev.Cmp(d.threshold) > 0 {
		d.Discontinuities = append(d.Discontinuities, Error{
			Node:   d.node,
			Track:  d.track,
			Offset: s.Program,
			Code:   "CLOCK_JUMP",
			Detail: "deviation " + dev.String() + "s exceeds threshold " + d.threshold.String() + "s",
		})
		d.reanchor(s)
		return true
	}
	d.samples = append(d.samples, s)
	if len(d.samples) > d.window {
		d.samples = d.samples[1:]
	}
	d.estimate()
	return false
}

func (d *DriftEstimator) reanchor(s Sample) {
	if d.anchored {
		d.Reanchors++
	}
	d.anchored = true
	d.anchor = s
	d.rate = d.nominal
	d.samples = append([]Sample(nil), s)
}

// estimate recomputes the drift rate as the slope across the window.
func (d *DriftEstimator) estimate() {
	first := d.samples[0]
	last := d.samples[len(d.samples)-1]
	dt := last.NodeClock - first.NodeClock
	if dt <= 0 {
		return
	}
	dp := last.Program.Sub(first.Program)
	if dp.Num <= 0 {
		return
	}
	d.rate = dp.Mul(R(1, dt))
}

// Rate returns the estimated program-seconds per node tick.
func (d *DriftEstimator) Rate() Rational { return d.rate }

// DriftPPM returns the estimated drift relative to nominal in parts per
// million (integer math, truncated).
func (d *DriftEstimator) DriftPPM() int64 {
	ratio := d.rate.Mul(R(d.nominal.Den, d.nominal.Num)) // rate / nominal
	ppm := ratio.Sub(R(1, 1)).Mul(R(1_000_000, 1))
	return ppm.Num / ppm.Den
}
