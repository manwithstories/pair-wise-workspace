// Package mediatime provides a rational-number time base shared by the
// timeline and audio subsystems so that cut points, PTS values and sample
// counts can be converted without accumulating floating-point error.
package mediatime

import "fmt"

// Rational is a time base expressed as Num/Den seconds per tick.
type Rational struct {
	Num int64
	Den int64
}

// Common time bases used across the pipeline.
var (
	Base48k   = R(1, 48000)   // audio sample clock
	Base90k   = R(1, 90000)   // MPEG-TS clock
	BaseMicro = R(1, 1000000) // microseconds
)

// R builds a normalized Rational (reduced, positive denominator).
func R(num, den int64) Rational {
	if den == 0 {
		panic("mediatime: zero denominator")
	}
	if den < 0 {
		num, den = -num, -den
	}
	g := gcd(abs64(num), den)
	if g > 1 {
		num /= g
		den /= g
	}
	return Rational{Num: num, Den: den}
}

// Base returns the time base 1/rate (e.g. Base(48000) is one audio sample).
func Base(rate int64) Rational { return R(1, rate) }

func (r Rational) Float64() float64 { return float64(r.Num) / float64(r.Den) }

func (r Rational) String() string { return fmt.Sprintf("%d/%d", r.Num, r.Den) }

// Time is a timestamp of Value ticks in the Base time base.
type Time struct {
	Value int64
	Base  Rational
}

// T builds a Time of value ticks in the given base.
func T(value int64, base Rational) Time { return Time{Value: value, Base: base} }

// Seconds builds a Time from whole seconds.
func Seconds(v int64) Time { return Time{Value: v, Base: R(1, 1)} }

// Micro builds a Time from microseconds.
func Micro(v int64) Time { return Time{Value: v, Base: BaseMicro} }

// Rescale converts t to the dst time base, rounding to nearest with halves
// rounded away from zero. Domain is bounded to broadcast workloads
// (|ticks| < 2^40, denominators < 2^24) where no intermediate overflows.
func (t Time) Rescale(dst Rational) Time {
	// v * (bn/bd) / (dn/dd) = v * bn * dd / (bd * dn)
	num, den := t.Base.Num*dst.Den, t.Base.Den*dst.Num
	g := gcd(abs64(num), den)
	if g > 1 {
		num /= g
		den /= g
	}
	return Time{Value: divRound(t.Value*num, den), Base: dst}
}

// Microseconds returns t converted to whole microseconds.
func (t Time) Microseconds() int64 { return t.Rescale(BaseMicro).Value }

// Float64 returns t in seconds.
func (t Time) Float64() float64 { return float64(t.Value) * t.Base.Float64() }

// Add returns t+o expressed in t's base.
func (t Time) Add(o Time) Time { return Time{Value: t.Value + o.Rescale(t.Base).Value, Base: t.Base} }

// Sub returns t-o expressed in t's base.
func (t Time) Sub(o Time) Time { return Time{Value: t.Value - o.Rescale(t.Base).Value, Base: t.Base} }

// Compare returns -1, 0 or 1 for a <, ==, > b.
func Compare(a, b Time) int {
	lhs, rhs := a.Value*a.Base.Num*b.Base.Den, b.Value*b.Base.Num*a.Base.Den
	switch {
	case lhs < rhs:
		return -1
	case lhs > rhs:
		return 1
	}
	return 0
}

// Samples converts t to a count of samples at the given rate, rounding to
// nearest. The rounding error is at most half a sample.
func (t Time) Samples(rate int64) int64 { return t.Rescale(Base(rate)).Value }

// FromSamples builds a Time from a sample count at the given rate.
func FromSamples(n, rate int64) Time { return Time{Value: n, Base: Base(rate)} }

func divRound(num, den int64) int64 {
	if den < 0 {
		num, den = -num, -den
	}
	if num >= 0 {
		return (num + den/2) / den
	}
	return -((-num + den/2) / den)
}

func gcd(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a == 0 {
		return 1
	}
	return a
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
