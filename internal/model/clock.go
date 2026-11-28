package model

import (
	"errors"
	"fmt"
	"math/bits"
	"strconv"
)

// Rat is an exact signed rational number (num/den) over int64, used for PTS,
// duration and audio sample positions. All arithmetic is overflow-checked;
// a non-zero origin is never normalized away (no subtraction against the
// first timestamp happens inside this type).
type Rat struct {
	num int64
	den int64 // always positive, or zero for the zero value 0/1
}

var (
	errOverflow = errors.New("rational arithmetic overflow")
	errZeroDen  = errors.New("zero denominator")
)

func gcd(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func mul64(a, b int64) (int64, bool) {
	// Signed multiply via unsigned 128-bit product; Go's constant conversion
	// gives the two's-complement interpretation of the words.
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	r := int64(lo)
	// Correct signed high word: unsigned hi minus (a<0)*b minus (b<0)*a.
	shi := int64(hi)
	if a < 0 {
		shi -= b
	}
	if b < 0 {
		shi -= a
	}
	// Product fits iff the signed high word is the sign extension of the low.
	var signExt int64
	if r < 0 {
		signExt = -1
	}
	if shi != signExt {
		return 0, false
	}
	return r, true
}

func add64(a, b int64) (int64, bool) {
	r := a + b
	if (r-a) != b || ((a^b) >= 0 && (r^a) < 0) {
		return 0, false
	}
	return r, true
}

func sub64(a, b int64) (int64, bool) {
	r := a - b
	if (r+b) != a || ((a^b) < 0 && (r^a) < 0) {
		return 0, false
	}
	return r, true
}

// NewRat builds a reduced rational. Denominator must be positive.
func NewRat(num, den int64) (Rat, error) {
	if den == 0 {
		return Rat{}, errZeroDen
	}
	if den < 0 {
		num = -num
		den = -den
	}
	if num == 0 {
		return Rat{num: 0, den: 1}, nil
	}
	g := int64(gcd(uint64(num)&0x7fffffffffffffff, uint64(den)))
	return Rat{num: num / g, den: den / g}, nil
}

// MustRat panics instead of returning an error; for compile-time constants.
func MustRat(num, den int64) Rat {
	r, err := NewRat(num, den)
	if err != nil {
		panic(err)
	}
	return r
}

// Num and Den expose the reduced components.
func (r Rat) Num() int64 {
	if r.den == 0 {
		return 0
	}
	return r.num
}
func (r Rat) Den() int64 {
	if r.den == 0 {
		return 1
	}
	return r.den
}

// IsZero reports whether the value equals zero (the zero value is zero).
func (r Rat) IsZero() bool { return r.num == 0 }

// Add returns r+o with overflow detection.
func (r Rat) Add(o Rat) (Rat, error) {
	rd, od := r.Den(), o.Den()
	an, ok1 := mul64(r.Num(), od)
	bn, ok2 := mul64(o.Num(), rd)
	den, ok3 := mul64(rd, od)
	num, ok4 := add64(an, bn)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return Rat{}, errOverflow
	}
	return NewRat(num, den)
}

// Sub returns r-o with overflow detection.
func (r Rat) Sub(o Rat) (Rat, error) {
	rd, od := r.Den(), o.Den()
	an, ok1 := mul64(r.Num(), od)
	bn, ok2 := mul64(o.Num(), rd)
	den, ok3 := mul64(rd, od)
	num, ok4 := sub64(an, bn)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return Rat{}, errOverflow
	}
	return NewRat(num, den)
}

// Mul returns r*o with overflow detection.
func (r Rat) Mul(o Rat) (Rat, error) {
	num, ok1 := mul64(r.Num(), o.Num())
	den, ok2 := mul64(r.Den(), o.Den())
	if !ok1 || !ok2 {
		return Rat{}, errOverflow
	}
	return NewRat(num, den)
}

// Cmp returns -1, 0, 1.
func (r Rat) Cmp(o Rat) int {
	an, ok1 := mul64(r.Num(), o.Den())
	bn, ok2 := mul64(o.Num(), r.Den())
	if !ok1 || !ok2 {
		panic(errOverflow)
	}
	switch {
	case an < bn:
		return -1
	case an > bn:
		return 1
	default:
		return 0
	}
}

// Floor returns the greatest integer <= r.
func (r Rat) Floor() int64 {
	n, d := r.Num(), r.Den()
	q := n / d
	if n < 0 && n%d != 0 {
		q--
	}
	return q
}

// Round returns the nearest integer, halves away from zero.
func (r Rat) Round() int64 {
	n, d := r.Num(), r.Den()
	if n >= 0 {
		return (n + d/2) / d
	}
	return -((-n + d/2) / d)
}

// Float64 is for diagnostics only; exact comparisons must use Cmp.
func (r Rat) Float64() float64 { return float64(r.Num()) / float64(r.Den()) }

// String renders the exact fraction.
func (r Rat) String() string {
	if r.Den() == 1 {
		return strconv.FormatInt(r.Num(), 10)
	}
	return fmt.Sprintf("%d/%d", r.Num(), r.Den())
}

// MarshalText / UnmarshalText make the rational JSON-safe.
func (r Rat) MarshalText() ([]byte, error) {
	return []byte(r.String()), nil
}

func (r *Rat) UnmarshalText(b []byte) error {
	v, err := ParseRat(string(b))
	if err != nil {
		return err
	}
	*r = v
	return nil
}

// ParseRat accepts "n", "n/d" forms.
func ParseRat(s string) (Rat, error) {
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			n, e1 := strconv.ParseInt(s[:i], 10, 64)
			d, e2 := strconv.ParseInt(s[i+1:], 10, 64)
			if e1 != nil || e2 != nil {
				return Rat{}, fmt.Errorf("bad rational %q", s)
			}
			return NewRat(n, d)
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return Rat{}, fmt.Errorf("bad rational %q", s)
	}
	return NewRat(n, 1)
}
