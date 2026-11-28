// Package media defines the shared timeline state, integer clock model,
// track dependency graph and fault model used by every pipeline stage.
package media

import (
	"errors"
	"math"
	"math/bits"
)

// Timescale is a clock rate in ticks per second.
type Timescale uint32

// Ticks is an integer position on a clock, in units of 1/Timescale seconds.
// All cross-track arithmetic is done on integer ticks; no floating point
// time ever enters the timeline.
type Ticks int64

// GlobalScale is the archive-wide exchange clock. Repaired timestamps from
// every track are rescaled onto this single scale so events can be ordered
// and indexed deterministically.
const GlobalScale Timescale = 1_000_000_000

// ErrTimescaleOverflow is returned when an exact integer conversion cannot
// be represented. Callers must surface this as FaultTimescaleOverflow; the
// value is never clamped or rounded into a fabricated timestamp.
var ErrTimescaleOverflow = errors.New("timescale conversion overflow")

// Rescale converts v from one timescale to another, truncating toward zero
// after computing the exact product v*to in 128-bit arithmetic.
func Rescale(v int64, from, to Timescale) (int64, error) {
	if from == to {
		return v, nil
	}
	if from == 0 || to == 0 {
		return 0, ErrTimescaleOverflow
	}
	neg := v < 0
	var uv uint64
	if neg {
		uv = uint64(-(v + 1)) + 1 // abs without overflowing on MinInt64
	} else {
		uv = uint64(v)
	}
	hi, lo := bits.Mul64(uv, uint64(to))
	if hi >= uint64(from) {
		return 0, ErrTimescaleOverflow
	}
	q, _ := bits.Div64(hi, lo, uint64(from))
	if q > math.MaxInt64 {
		return 0, ErrTimescaleOverflow
	}
	out := int64(q)
	if neg {
		out = -out
	}
	return out, nil
}

// AddChecked adds two tick values, reporting overflow instead of wrapping.
func AddChecked(a, b int64) (int64, error) {
	s := a + b
	if (b > 0 && s < a) || (b < 0 && s > a) {
		return 0, ErrTimescaleOverflow
	}
	return s, nil
}
