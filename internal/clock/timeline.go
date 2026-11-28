// Package clock provides the single timeline shared by every pipeline stage.
//
// Architecturally there is exactly one notion of time in the archive: the
// integer source sample index at the project rate.  Every other rate is a
// rational relabelling of that index, so durations can be compared and
// re-emitted as microseconds without ever accumulating floating point drift.
package clock

import (
	"fmt"
	"math/big"

	"github.com/clearliu/archivectl/internal/fault"
)

// MicrosPerSecond is the denominator used for manifest timestamps.
const MicrosPerSecond = 1_000_000

// Timeline converts between sample indexes and wall-clock durations using
// exact rational arithmetic.
type Timeline struct {
	rate uint32
}

// New returns a timeline clocked at rate samples per second.
func New(rate uint32) (Timeline, error) {
	if rate == 0 || rate > 384000 {
		return Timeline{}, fault.Formatf("clock", "sample rate %d is invalid", rate)
	}
	return Timeline{rate: rate}, nil
}

// Rate returns the samples-per-second of the timeline.
func (t Timeline) Rate() uint32 { return t.rate }

// Micros returns the exact number of microseconds covered by n samples.
// It rounds half away from zero on the microsecond boundary, matching the
// manifest's integer microsecond timestamps.
func (t Timeline) Micros(n int64) int64 {
	// micros = n * 1e6 / rate; compute with one rounding step.
	num := new(big.Int).Mul(big.NewInt(n), big.NewInt(MicrosPerSecond))
	q, r := new(big.Int).QuoRem(num, big.NewInt(int64(t.rate)), new(big.Int))
	// Round half up on absolute remainder.
	twice := new(big.Int).Mul(new(big.Int).Abs(r), big.NewInt(2))
	if twice.Cmp(big.NewInt(int64(t.rate))) >= 0 {
		if n >= 0 {
			q.Add(q, big.NewInt(1))
		} else {
			q.Sub(q, big.NewInt(1))
		}
	}
	return q.Int64()
}

// SamplesAt returns the sample index on t that is nearest to the supplied
// source sample index measured on sourceRate.  The conversion is exact: an
// index i on sourceRate maps to i*t.rate/sourceRate, rounded to nearest.
func (t Timeline) SamplesAt(sourceRate uint32, index int64) (int64, error) {
	if sourceRate == 0 {
		return 0, fault.Formatf("clock", "source sample rate is zero")
	}
	if sourceRate == t.rate {
		return index, nil
	}
	num := new(big.Int).Mul(big.NewInt(index), big.NewInt(int64(t.rate)))
	q, r := new(big.Int).QuoRem(num, big.NewInt(int64(sourceRate)), new(big.Int))
	if new(big.Int).Mul(new(big.Int).Abs(r), big.NewInt(2)).Cmp(big.NewInt(int64(sourceRate))) >= 0 {
		if index >= 0 {
			q.Add(q, big.NewInt(1))
		} else {
			q.Sub(q, big.NewInt(1))
		}
	}
	return q.Int64(), nil
}

// ConvertRange maps a half-open source frame range [start,end) to the target
// timeline.  Both endpoints are converted independently so adjacent ranges
// stay adjacent (no gaps or overlaps).
func (t Timeline) ConvertRange(sourceRate uint32, start, end int64) (int64, int64, error) {
	if start < 0 || end < start {
		return 0, 0, fault.Formatf("clock", "invalid frame range [%d,%d)", start, end)
	}
	s, err := t.SamplesAt(sourceRate, start)
	if err != nil {
		return 0, 0, err
	}
	e, err := t.SamplesAt(sourceRate, end)
	if err != nil {
		return 0, 0, err
	}
	return s, e, nil
}

// Step is a rational resampling step used for exact proportional mapping of a
// single frame index without per-call big.Int allocation for common rates.
type Step struct {
	src, dst uint32
	// g reduces src/dst to lowest terms so the index maths stays small.
	g uint32
}

// NewStep builds a rational conversion from src to dst.
func NewStep(src, dst uint32) (Step, error) {
	if src == 0 || dst == 0 {
		return Step{}, fault.Formatf("clock", "ratios require non-zero rates (src=%d dst=%d)", src, dst)
	}
	return Step{src: src, dst: dst, g: gcd(src, dst)}, nil
}

// Apply converts index on the source rate to the destination rate, rounding
// half away from zero.  It avoids big.Int for values that fit in int64.
func (s Step) Apply(index int64) int64 {
	if s.src == s.dst {
		return index
	}
	mul := int64(s.dst / s.g)
	div := int64(s.src / s.g)
	return roundDiv(index*mul, div)
}

func roundDiv(n, d int64) int64 {
	if d < 0 {
		n, d = -n, -d
	}
	q := n / d
	r := n % d
	if r < 0 {
		r = -r
	}
	if 2*r >= d {
		if n >= 0 {
			q++
		} else {
			q--
		}
	}
	return q
}

func gcd(a, b uint32) uint32 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// FramesForDuration returns how many samples at rate cover d exactly, rounding
// up so a partial trailing frame is never silently truncated.
func FramesForDuration(rate uint32, micros int64) (int64, error) {
	if rate == 0 {
		return 0, fault.Formatf("clock", "sample rate is zero")
	}
	if micros < 0 {
		return 0, fault.Formatf("clock", "negative duration %d us", micros)
	}
	n := micros * int64(rate)
	if n%MicrosPerSecond != 0 {
		return n/MicrosPerSecond + 1, nil
	}
	return n / MicrosPerSecond, nil
}

// String renders the timeline for diagnostics.
func (t Timeline) String() string { return fmt.Sprintf("%d Hz", t.rate) }
