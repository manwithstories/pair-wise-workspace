// Package timebase implements exact rational time arithmetic on an integer
// 90 kHz tick grid. All conversions between foreign timescales and the
// internal grid are performed with integer math; floating point is never
// used to accumulate or convert media time, so no drift can build up.
package timebase

import (
	"errors"
	"math/big"
)

// TicksPerSecond is the internal reference clock: 90 kHz, the classic
// MPEG-2 / HLS media timescale.
const TicksPerSecond int64 = 90000

// ErrOverflow means a rational conversion did not fit in an int64 tick.
var ErrOverflow = errors.New("timebase: integer overflow during tick conversion")

// Rational is an exact ratio Num/Den with Den > 0. It is immutable.
type Rational struct {
	num int64
	den int64
}

// New returns Num/Den. Den must be strictly positive.
func New(num, den int64) (Rational, error) {
	if den <= 0 {
		return Rational{}, errors.New("timebase: denominator must be positive")
	}
	if num == 0 {
		return Rational{0, den}, nil
	}
	g := gcd(abs64(num), den)
	return Rational{num / g, den / g}, nil
}

// MustNew is New that panics on an invalid denominator. It is intended for
// compile-time-known constants such as the 90 kHz grid.
func MustNew(num, den int64) Rational {
	r, err := New(num, den)
	if err != nil {
		panic(err)
	}
	return r
}

// Num returns the (reduced) numerator.
func (r Rational) Num() int64 { return r.num }

// Den returns the (reduced, positive) denominator.
func (r Rational) Den() int64 { return r.den }

// Grid is the internal 90 kHz rational (90000/1).
var Grid = MustNew(TicksPerSecond, 1)

// Scale converts value measured in scale `from` (ticks per second) into the
// internal 90 kHz grid, rounding half away from zero. It returns
// ErrOverflow if the result does not fit an int64.
func Scale(value int64, from int64) (int64, error) {
	if from <= 0 {
		return 0, errors.New("timebase: source timescale must be positive")
	}
	if value == 0 {
		return 0, nil
	}
	// value * 90000 / from, evaluated with arbitrary precision so that
	// intermediate products can never silently wrap.
	num := new(big.Int).Mul(big.NewInt(value), big.NewInt(TicksPerSecond))
	q := new(big.Int).Quo(num, big.NewInt(from))
	rem := new(big.Int).Rem(num, big.NewInt(from))
	// Round half away from zero.
	twoRem := new(big.Int).Abs(rem)
	twoRem.Mul(twoRem, big.NewInt(2))
	if twoRem.Cmp(big.NewInt(from)) >= 0 {
		if value >= 0 {
			q.Add(q, big.NewInt(1))
		} else {
			q.Sub(q, big.NewInt(1))
		}
	}
	if !q.IsInt64() {
		return 0, ErrOverflow
	}
	return q.Int64(), nil
}

// ScaleRange converts a start/duration pair and guarantees the end tick is
// derived from the exact source end (start+dur), never from two separately
// rounded values, so an interval never collapses or inverts.
func ScaleRange(start, duration int64, from int64) (startTick, endTick int64, err error) {
	if duration < 0 {
		return 0, 0, errors.New("timebase: negative duration")
	}
	startTick, err = Scale(start, from)
	if err != nil {
		return 0, 0, err
	}
	endTick, err = Scale(start+duration, from)
	if err != nil {
		if errors.Is(err, ErrOverflow) {
			return 0, 0, ErrOverflow
		}
		return 0, 0, err
	}
	if endTick < startTick {
		return 0, 0, errors.New("timebase: converted end precedes start")
	}
	return startTick, endTick, nil
}

// ToSeconds renders a tick count as an exact fraction of a second.
func ToSeconds(tick int64) Rational {
	r, _ := New(tick, TicksPerSecond)
	return r
}

// FloatSeconds returns tick / 90000 as float64. It is used only for HLS
// EXTINF output, never for alignment decisions.
func FloatSeconds(tick int64) float64 {
	return float64(tick) / float64(TicksPerSecond)
}

// Mul scales value by r with half-away-from-zero rounding, overflow checked.
func Mul(value int64, r Rational) (int64, error) {
	num := new(big.Int).Mul(big.NewInt(value), big.NewInt(r.num))
	q := new(big.Int).Quo(num, big.NewInt(r.den))
	rem := new(big.Int).Rem(num, big.NewInt(r.den))
	twoRem := new(big.Int).Abs(rem)
	twoRem.Mul(twoRem, big.NewInt(2))
	if twoRem.Cmp(big.NewInt(r.den)) >= 0 {
		if (value >= 0) == (r.num >= 0) {
			q.Add(q, big.NewInt(1))
		} else {
			q.Sub(q, big.NewInt(1))
		}
	}
	if !q.IsInt64() {
		return 0, ErrOverflow
	}
	return q.Int64(), nil
}

func gcd(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
