// Package clock provides exact rational time arithmetic for MP4 media
// timelines. No floating point value is ever used as an authoritative
// time: every comparison, sum and conversion below is carried out on
// integers.
package clock

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
)

// ErrZeroTimescale is returned when a rational value is built against a
// media timescale of zero, which carries no meaningful time base.
var ErrZeroTimescale = errors.New("clock: zero timescale")

// ErrOverflow is returned when an arithmetic operation would leave the
// representable int64 range.
var ErrOverflow = errors.New("clock: integer overflow")

// ErrInvalidRate is returned when a tick rate is not strictly positive.
var ErrInvalidRate = errors.New("clock: invalid tick rate")

// Rate is a positive number of ticks per second. MP4 sigma uses this both
// for media timescales (mdhd/emsg) and for derived rates such as
// microseconds-per-second.
type Rate int64

// NewRate validates and constructs a Rate.
func NewRate(ticksPerSecond int64) (Rate, error) {
	if ticksPerSecond <= 0 {
		return 0, ErrInvalidRate
	}
	return Rate(ticksPerSecond), nil
}

// MustRate constructs a Rate and panics if it is invalid. It is intended
// for compile-time constants in tests and internal call sites.
func MustRate(ticksPerSecond int64) Rate {
	r, err := NewRate(ticksPerSecond)
	if err != nil {
		panic(err)
	}
	return r
}

// Ticks returns the raw ticks-per-second value.
func (r Rate) Ticks() int64 { return int64(r) }

// Duration is an exact number of ticks on a given Rate.
type Duration struct {
	ticks int64
	rate  Rate
}

// NewDuration builds a duration of ticks on the given rate.
func NewDuration(ticks int64, rate Rate) (Duration, error) {
	if rate <= 0 {
		return Duration{}, ErrZeroTimescale
	}
	return Duration{ticks: ticks, rate: rate}, nil
}

// ZeroDuration returns a duration of zero on the given rate.
func ZeroDuration(rate Rate) (Duration, error) {
	return NewDuration(0, rate)
}

// Ticks returns the integer tick count.
func (d Duration) Ticks() int64 { return d.ticks }

// Rate returns the tick rate the duration is expressed in.
func (d Duration) Rate() Rate { return d.rate }

// WithTicks returns a duration of ticks on rate. It is the construction
// helper used by decoders that already hold validated rates; an invalid
// rate yields a zero-value duration rather than panicking.
func (d Duration) WithTicks(ticks int64, rate Rate) Duration {
	if rate <= 0 {
		return Duration{}
	}
	return Duration{ticks: ticks, rate: rate}
}

// IsZero reports whether the duration is exactly zero ticks.
func (d Duration) IsZero() bool { return d.ticks == 0 }

// Add returns the sum of two durations that share the same rate. Durations
// with different rates return ErrInvalidRate rather than silently
// rescaling, because the caller must choose a common rate explicitly.
func (d Duration) Add(o Duration) (Duration, error) {
	if d.rate != o.rate {
		return Duration{}, fmt.Errorf("%w: cannot add %d/%d and %d/%d",
			ErrInvalidRate, d.ticks, d.rate, o.ticks, o.rate)
	}
	sum, ok := addInt64(d.ticks, o.ticks)
	if !ok {
		return Duration{}, ErrOverflow
	}
	return Duration{ticks: sum, rate: d.rate}, nil
}

// Sub returns d - o for durations that share the same rate. The result may
// be negative; that is a well-defined offset, not an error.
func (d Duration) Sub(o Duration) (Duration, error) {
	if d.rate != o.rate {
		return Duration{}, fmt.Errorf("%w: cannot subtract %d/%d and %d/%d",
			ErrInvalidRate, d.ticks, d.rate, o.ticks, o.rate)
	}
	if o.ticks == math.MinInt64 {
		return Duration{}, ErrOverflow
	}
	diff, ok := addInt64(d.ticks, -o.ticks)
	if !ok {
		return Duration{}, ErrOverflow
	}
	return Duration{ticks: diff, rate: d.rate}, nil
}

// Cmp compares two durations on the same rate.
func (d Duration) Cmp(o Duration) (int, error) {
	if d.rate != o.rate {
		return 0, fmt.Errorf("%w: cannot compare %d/%d and %d/%d",
			ErrInvalidRate, d.ticks, d.rate, o.ticks, o.rate)
	}
	switch {
	case d.ticks < o.ticks:
		return -1, nil
	case d.ticks > o.ticks:
		return 1, nil
	default:
		return 0, nil
	}
}

// Rescale converts d to another rate, truncating toward zero the way the
// ISO/IEC 14496-12 sample-table arithmetic does. A truncation remainder is
// reported through exact so callers can detect that information was lost.
func (d Duration) Rescale(to Rate) (Duration, bool, error) {
	if to <= 0 {
		return Duration{}, false, ErrZeroTimescale
	}
	neg := d.ticks < 0
	mag := uint64(d.ticks)
	if neg {
		mag = -mag // two's complement negation of the magnitude
	}
	hi, lo := bits.Mul64(mag, uint64(to))
	if hi != 0 {
		return Duration{}, false, ErrOverflow
	}
	q, rem := bits.Div64(0, lo, uint64(d.rate))
	if q > uint64(1<<63-1) {
		return Duration{}, false, ErrOverflow
	}
	tq := int64(q)
	if neg {
		tq = -tq
	}
	return Duration{ticks: tq, rate: to}, rem == 0, nil
}

// Micros returns the duration rounded toward zero in microseconds. It is
// meant for display and latency accounting, never for timeline decisions.
func (d Duration) Micros() (int64, error) {
	d2, _, err := d.Rescale(MicrosecondRate)
	if err != nil {
		return 0, err
	}
	return d2.ticks, nil
}

// MicrosecondRate is the common output rate used by reports.
var MicrosecondRate = MustRate(1_000_000)

// Timeline is a rational mapping from an MP4 media timescale onto an
// absolute presentation origin expressed in microseconds. The origin may
// be negative, which is how edit lists that start before media time zero
// are represented.
type Timeline struct {
	rate   Rate
	origin int64 // microseconds
}

// NewTimeline builds a timeline for the given media timescale. A zero
// timescale is rejected because it cannot map ticks to wall time.
func NewTimeline(rate Rate) (Timeline, error) {
	if rate <= 0 {
		return Timeline{}, ErrZeroTimescale
	}
	return Timeline{rate: rate}, nil
}

// Rate returns the media timescale of the timeline.
func (t Timeline) Rate() Rate { return t.rate }

// Origin returns the presentation origin in microseconds.
func (t Timeline) Origin() int64 { return t.origin }

// WithOrigin returns a copy of the timeline shifted by originMicros.
func (t Timeline) WithOrigin(originMicros int64) Timeline {
	t.origin = originMicros
	return t
}

// At converts an absolute tick position into a timeline point. The result
// is exact: the microsecond value is derived with integer division and the
// exact flag says whether the division was lossless.
func (t Timeline) At(d Duration) (Point, error) {
	if d.rate != t.rate {
		return Point{}, fmt.Errorf("%w: timeline rate %d, duration rate %d",
			ErrInvalidRate, t.rate, d.rate)
	}
	micros, exact, err := d.Rescale(MicrosecondRate)
	if err != nil {
		return Point{}, err
	}
	abs, ok := addInt64(micros.ticks, t.origin)
	if !ok {
		return Point{}, ErrOverflow
	}
	return Point{
		MediaTicks: d.ticks,
		Rate:       t.rate,
		Micros:     abs,
		Exact:      exact,
	}, nil
}

// AtMicros converts an absolute microsecond position into a timeline
// point, keeping the exactness flag.
func (t Timeline) AtMicros(micros int64) Point {
	return Point{Micros: micros, Rate: t.rate, Exact: true}
}

// Point is a resolved position on a Timeline. Micros is authoritative for
// cross-track comparison; MediaTicks is retained for round-tripping back
// to the source track.
type Point struct {
	MediaTicks int64
	Rate       Rate
	Micros     int64
	Exact      bool
}

// SubMicros returns the signed distance between two points measured in
// microseconds. Both points are already absolute, so no rate is involved.
func SubMicros(a, b Point) int64 { return a.Micros - b.Micros }

// addInt64 returns a+b and whether the result fits in int64.
func addInt64(a, b int64) (int64, bool) {
	sum := a + b
	// Overflow happened when the sign of both operands agrees but differs
	// from the sign of the result.
	if (a >= 0) == (b >= 0) && (sum >= 0) != (a >= 0) {
		return 0, false
	}
	return sum, true
}
