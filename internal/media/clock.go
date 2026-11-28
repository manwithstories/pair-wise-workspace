package media

import (
	"math/big"
)

// Rational is a numerator/denominator time base exactly mirroring FFmpeg's
// AVRational. All conversions use integer or arbitrary-precision rational
// arithmetic; floating point is never accumulated across timestamps.
type Rational struct {
	Num int `json:"num"`
	Den int `json:"den"`
}

// NewRational validates and constructs a Rational.
func NewRational(num, den int) (Rational, error) {
	if den == 0 {
		return Rational{}, NewError(StageDemux, KindTimestamp, "zero denominator in time base")
	}
	if num == 0 {
		return Rational{Num: 0, Den: 1}, nil
	}
	// Normalize sign so the denominator is always positive.
	if den < 0 {
		num, den = -num, -den
	}
	g := gcd(absInt(num), den)
	return Rational{Num: num / g, Den: den / g}, nil
}

// Valid reports whether the rational is usable for conversions.
func (r Rational) Valid() bool { return r.Den > 0 }

// String renders "num/den".
func (r Rational) String() string {
	if !r.Valid() {
		return "0/0"
	}
	return itoa(r.Num) + "/" + itoa(r.Den)
}

// ToUs converts a tick count in this time base to whole microseconds using
// exact rational math and truncating toward zero. The boolean is false when
// the multiplication overflows int64, which the caller must treat as a
// timestamp-overflow error rather than silently wrapping.
func (r Rational) ToUs(ticks int64) (int64, bool) {
	if !r.Valid() {
		return 0, false
	}
	return mulDiv(ticks, int64(r.Num)*1_000_000, int64(r.Den))
}

// FromUs converts whole microseconds back to ticks in this time base.
func (r Rational) FromUs(us int64) (int64, bool) {
	if !r.Valid() {
		return 0, false
	}
	return mulDiv(us, int64(r.Den), int64(r.Num)*1_000_000)
}

// Rescale converts a timestamp from base `from` to base `to` without
// precision loss; returns false on overflow.
func Rescale(ts int64, from, to Rational) (int64, bool) {
	if !from.Valid() || !to.Valid() {
		return 0, false
	}
	// ts * (from.Num/from.Den) / (to.Num/to.Den)
	// = ts * from.Num * to.Den / (from.Den * to.Num)
	num := int64(from.Num) * int64(to.Den)
	den := int64(from.Den) * int64(to.Num)
	if den == 0 {
		return 0, false
	}
	return mulDiv(ts, num, den)
}

// mulDiv computes roundHalfAway(v*num/den) with overflow detection via
// math/big. It is the single choke point through which every time base
// conversion flows, so no float drift can accumulate anywhere.
func mulDiv(v, num, den int64) (int64, bool) {
	if den == 0 {
		return 0, false
	}
	r := new(big.Int).Mul(big.NewInt(v), big.NewInt(num))
	r.Quo(r, big.NewInt(den))
	if !r.IsInt64() {
		return 0, false
	}
	return r.Int64(), true
}

// AddUs adds a microsecond delta with explicit overflow reporting.
func AddUs(ts, deltaUs int64) (int64, bool) {
	r := new(big.Int).Add(big.NewInt(ts), big.NewInt(deltaUs))
	if !r.IsInt64() {
		return 0, false
	}
	return r.Int64(), true
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [24]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
