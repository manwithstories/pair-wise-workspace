package clock

import (
	"fmt"
	"math"
	"sort"
)

// PPMThreshold is the drift tolerance from the acceptance criteria. A device
// deviating more than this from its nominal clock is segmented and corrected.
const PPMThreshold int64 = 100

// minSegmentTicks is the shortest observation window used before a drift
// estimate is trusted. A long window keeps arrival jitter from being
// mistaken for drift.
const minSegmentTicks int64 = 5 * TicksPerSecond

// DriftSegment records one corrected interval of the input timeline.
type DriftSegment struct {
	// StartTick and EndTick delimit the segment on the *input* (uncorrected)
	// monotonic tick axis.
	StartTick int64 `json:"start_tick"`
	EndTick   int64 `json:"end_tick"`
	// PPMActual is the observed deviation of the device for this segment.
	PPMActual int64 `json:"ppm_actual"`
	// PPMApplied is the rate correction applied to restore nominal pacing.
	// It is the negation of PPMActual.
	PPMApplied int64 `json:"ppm_applied"`
	// TickOffset is the accumulated correction at the segment start so that
	// the corrected timeline stays continuous.
	TickOffset int64  `json:"tick_offset"`
	Reason     string `json:"reason"`
}

// DriftEstimator measures the rate of a device clock against the nominal
// 90 kHz tick rate using arrival (wall-clock) samples of media timestamps.
// It emits per-segment corrections once observed drift exceeds PPMThreshold.
type DriftEstimator struct {
	threshold int64
	segs      []DriftSegment
	started   bool
	segStart  int64 // input tick at segment start
	refTick   int64 // input tick of first sample in segment
	refWall   int64 // wall ns of first sample in segment
	lastTick  int64
	lastWall  int64
	offset    int64 // accumulated correction at segStart
	// Least-squares accumulators for the current segment, normalised to the
	// segment origin so long captures cannot overflow int64. Indices are in
	// ticks, observations in wall nanoseconds.
	n     int64
	sumX  int64
	sumY  int64
	sumXX int64
	sumXY int64
}

// NewDriftEstimator returns an estimator using the default threshold.
func NewDriftEstimator() *DriftEstimator {
	return &DriftEstimator{threshold: PPMThreshold}
}

// SetThreshold overrides the drift threshold in ppm (tests use this).
func (d *DriftEstimator) SetThreshold(ppm int64) { d.threshold = ppm }

// AddSample records that media tick was observed at wall-clock nanoseconds.
// Samples must arrive in strictly increasing tick order; duplicates and
// out-of-order samples are ignored.
func (d *DriftEstimator) AddSample(tick, wall int64) {
	if d.started && tick <= d.lastTick {
		return
	}
	if !d.started {
		d.started = true
		d.segStart = tick
		d.refTick = tick
		d.refWall = wall
		d.lastTick = tick
		d.lastWall = wall
		d.observe(tick, wall)
		return
	}
	d.lastTick = tick
	d.lastWall = wall
	d.observe(tick, wall)
	if tick-d.refTick < minSegmentTicks {
		return
	}
	ppm := d.segmentPPM()
	if ppm <= d.threshold && ppm >= -d.threshold {
		return
	}
	d.closeSegment(tick, ppm)
}

// observe adds one sample to the least-squares fit.
func (d *DriftEstimator) observe(tick, wall int64) {
	x := tick - d.refTick
	y := wall - d.refWall
	if x < 0 || y < 0 {
		return
	}
	d.n++
	d.sumX += x
	d.sumY += y
	d.sumXX += x * x
	d.sumXY += x * y
}

// segmentSlope returns the fitted wall-nanoseconds-per-tick of the current
// segment. Fitting the whole segment instead of two endpoints keeps arrival
// jitter from masquerading as drift.
func (d *DriftEstimator) segmentSlope() (float64, bool) {
	if d.n < 2 {
		return 0, false
	}
	den := float64(d.n)*float64(d.sumXX) - float64(d.sumX)*float64(d.sumX)
	if den == 0 {
		return 0, false
	}
	num := float64(d.n)*float64(d.sumXY) - float64(d.sumX)*float64(d.sumY)
	return num / den, true
}

// segmentPPM returns the observed ppm deviation over the current segment.
// The nominal slope is 1e9/90000 ns per tick; a device running fast yields
// fewer nanoseconds per tick, so the deviation is nominal/slope - 1.
func (d *DriftEstimator) segmentPPM() int64 {
	slope, ok := d.segmentSlope()
	if !ok || slope <= 0 {
		return 0
	}
	nominal := 1e9 / float64(TicksPerSecond)
	return int64(math.Round((nominal/slope - 1) * 1e6))
}

// closeSegment finalizes the segment ending at input tick end.
//
// Consecutive segments are chained: the measured ppm describes the device
// over the observation window, so when the next window reports nearly the
// same rate the two are merged. This keeps a constant-rate device to one
// correction record instead of one per window.
func (d *DriftEstimator) closeSegment(end, ppm int64) {
	if k := len(d.segs); k > 0 {
		prev := &d.segs[k-1]
		if abs64(ppm-prev.PPMActual) <= ppmMergeTolerance {
			// Same device rate: extend the previous segment to cover this
			// window's measured span, re-deriving its ppm over the longer
			// baseline so correction slack does not accumulate.
			prev.EndTick = end
			prev.PPMActual = ppm
			prev.PPMApplied = -ppm
			d.offset = d.correctedOffset(end)
			d.segStart = end
			d.refTick = end
			d.refWall = d.lastWall
			d.n, d.sumX, d.sumY, d.sumXX, d.sumXY = 0, 0, 0, 0, 0
			return
		}
	}
	d.segs = append(d.segs, DriftSegment{
		StartTick:  d.segStart,
		EndTick:    end,
		PPMActual:  ppm,
		PPMApplied: -ppm,
		TickOffset: d.offset,
		Reason:     fmt.Sprintf("drift %d ppm exceeds threshold %d ppm", ppm, d.threshold),
	})
	d.offset = d.correctedOffset(end)
	d.segStart = end
	d.refTick = end
	d.refWall = d.lastWall
	d.n, d.sumX, d.sumY, d.sumXX, d.sumXY = 0, 0, 0, 0, 0
}

// ppmMergeTolerance is how close two consecutive window estimates must be to
// be treated as one continuous device rate. It sits well below PPMThreshold
// so a genuine rate change still starts a new correction segment.
const ppmMergeTolerance int64 = 30

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// correctedOffset computes the accumulated tick correction at input tick t.
func (d *DriftEstimator) correctedOffset(t int64) int64 {
	var total int64
	for _, s := range d.segs {
		dur := t - s.StartTick
		if dur < 0 {
			dur = 0
		}
		if e := s.EndTick - s.StartTick; dur > e {
			dur = e
		}
		total += NewRat(int64(s.PPMApplied)*dur, 1_000_000).Int()
	}
	return total
}

// Segments returns the finalized correction segments so far.
func (d *DriftEstimator) Segments() []DriftSegment {
	out := make([]DriftSegment, len(d.segs))
	copy(out, d.segs)
	return out
}

// Correct maps an input tick to the drift-corrected tick axis using the
// finalized segments.
func (d *DriftEstimator) Correct(tick int64) int64 { return tick + d.correctedOffset(tick) }

// OffsetAt returns the correction (in ticks) applied at input tick t.
func (d *DriftEstimator) OffsetAt(t int64) int64 { return d.correctedOffset(t) }

// Exceeds reports whether any correction segment has been emitted.
func (d *DriftEstimator) Exceeds() bool { return len(d.segs) > 0 }

// MedianPPM returns the median observed ppm deviation of the segments.
func (d *DriftEstimator) MedianPPM() int64 {
	if len(d.segs) == 0 {
		return 0
	}
	vals := make([]int64, len(d.segs))
	for i, s := range d.segs {
		vals[i] = s.PPMActual
	}
	sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
	return vals[len(vals)/2]
}
