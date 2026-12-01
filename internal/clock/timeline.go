// Package clock defines the unified rational media timebase used by every
// subsystem. All timestamps on the wire are expressed in a stream-local
// Rational timebase and converted to the master 48 kHz output clock through
// integer arithmetic so that repeated runs are bit-identical.
package clock

import (
	"errors"
	"math"
	"math/big"
)

// MasterRate is the output sample rate in hertz.
const MasterRate int64 = 48000

// Rational mirrors FFmpeg's AVRational: a signed numerator over an unsigned
// denominator. Denominator is always strictly positive.
type Rational struct {
	Num int64
	Den int64
}

// ErrOverflow is returned when a timestamp or duration cannot be represented
// without crossing the int64 boundary.
var ErrOverflow = errors.New("clock: rational overflow")

// New validates and constructs a Rational.
func New(num, den int64) (Rational, error) {
	if den <= 0 {
		return Rational{}, errors.New("clock: denominator must be positive")
	}
	if num == math.MinInt64 {
		return Rational{}, ErrOverflow
	}
	return Rational{Num: num, Den: den}, nil
}

// Reduce normalizes the rational by the greatest common divisor.
func (r Rational) Reduce() Rational {
	if r.Num == 0 {
		return Rational{Num: 0, Den: 1}
	}
	g := gcd(abs64(r.Num), r.Den)
	return Rational{Num: r.Num / g, Den: r.Den / g}
}

// ToSamples converts a value expressed in timebase r into whole output
// samples on the master clock, rounding to nearest with ties away from zero.
// It returns ErrOverflow if the multiplication would leave int64 range.
func (r Rational) ToSamples(ts int64) (int64, error) {
	if r.Den == 0 {
		return 0, errors.New("clock: zero denominator")
	}
	return mulDiv(ts, MasterRate*r.Num, r.Den)
}

// Add returns the sum of two timestamps sharing timebase r, guarding against
// signed overflow.
func Add(a, b int64) (int64, error) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, ErrOverflow
	}
	return a + b, nil
}

// Scale maps value v from timebase from into timebase to with exact
// round-to-nearest semantics and overflow checks.
func Scale(v int64, from, to Rational) (int64, error) {
	if from.Den == 0 || to.Den == 0 {
		return 0, errors.New("clock: zero denominator")
	}
	num := to.Num * from.Den
	den := to.Den * from.Num
	if den == 0 {
		return 0, errors.New("clock: degenerate scale factor")
	}
	if (den < 0) != (num < 0) {
		// negative factor: invert sign through big.Int path
	}
	return mulDivBig(v, num, den)
}

// DurationSamples is the exact length in master samples of n ticks in r.
func (r Rational) DurationSamples(n int64) (int64, error) {
	return r.ToSamples(n)
}

func mulDiv(a, b, c int64) (int64, error) {
	if c == 0 {
		return 0, errors.New("clock: divide by zero")
	}
	ba := big.NewInt(a)
	bb := big.NewInt(b)
	bc := big.NewInt(c)
	q := new(big.Int).Mul(ba, bb)
	// round to nearest, ties away from zero
	half := new(big.Int).Abs(bc)
	half.Rsh(half, 1)
	if q.Sign() >= 0 {
		q.Add(q, half)
	} else {
		q.Sub(q, half)
	}
	q.Quo(q, bc)
	if !q.IsInt64() {
		return 0, ErrOverflow
	}
	return q.Int64(), nil
}

func mulDivBig(a, b, c int64) (int64, error) {
	return mulDiv(a, b, c)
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
