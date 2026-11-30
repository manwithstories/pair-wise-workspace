package clock

import (
	"fmt"
	"sort"
)

// PPMThreshold is the drift tolerance from the acceptance criteria. A device
// deviating more than this from its nominal clock is segmented and corrected.
const PPMThreshold int64 = 100

// minSegmentTicks is the shortest observation window used before a drift
// estimate is trusted. 2 seconds of ticks keeps rounding noise below the ppm
// threshold.
const minSegmentTicks int64 = 2 * TicksPerSecond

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
		return
	}
	d.lastTick = tick
	d.lastWall = wall
	if tick-d.refTick < minSegmentTicks {
		return
	}
	ppm := d.segmentPPM()
	if ppm <= d.threshold && ppm >= -d.threshold {
		return
	}
	d.closeSegment(tick, ppm)
}

// segmentPPM returns the observed ppm deviation over the current segment.
// Deviation = (device pacing / nominal pacing - 1) * 1e6, where device pacing
// is ticks per wall nanosecond and nominal pacing is 90000/1e9.
func (d *DriftEstimator) segmentPPM() int64 {
	dt := d.lastTick - d.refTick
	dw := d.lastWall - d.refWall
	if dt <= 0 || dw <= 0 {
		return 0
	}
	ratio := NewRat(dt*1_000_000_000, dw*TicksPerSecond)
	return ratio.Mul(NewRat(1_000_000, 1)).Int() - 1_000_000
}

// closeSegment finalizes the segment ending at input tick end.
func (d *DriftEstimator) closeSegment(end, ppm int64) {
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
