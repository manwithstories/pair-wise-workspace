// Package clock implements exact rational media timing. All cumulative
// arithmetic uses integers; float conversion exists only for presentation.
package clock

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// TickRate is the common timeline resolution: 90 kHz, the MPEG system clock.
// Each supported frame rate maps to an integral number of ticks per frame
// (24 -> 3750, 25 -> 3600, 30 -> 3000, 30000/1001 -> 3003), so mixed-rate
// sources can share one exact timeline without floating point.
const TickRate int64 = 90000

// Rational is an exact fraction. Construct via New so it stays normalized
// with a positive denominator.
type Rational struct {
	Num int64
	Den int64
}

// New normalizes num/den and rejects a zero denominator.
func New(num, den int64) (Rational, error) {
	if den == 0 {
		return Rational{}, errors.New("clock: zero denominator")
	}
	if num == math.MinInt64 || den == math.MinInt64 {
		return Rational{}, errors.New("clock: rational component out of range")
	}
	if den < 0 {
		num, den = -num, -den
	}
	g := gcd(abs64(num), den)
	return Rational{Num: num / g, Den: den / g}, nil
}

// MustNew is the constructor for compile-time-known safe constants.
func MustNew(num, den int64) Rational {
	r, err := New(num, den)
	if err != nil {
		panic(err)
	}
	return r
}

// IsZero reports whether the fraction is exactly zero.
func (r Rational) IsZero() bool { return r.Num == 0 }

// Sign returns -1, 0 or 1.
func (r Rational) Sign() int {
	switch {
	case r.Num < 0:
		return -1
	case r.Num > 0:
		return 1
	default:
		return 0
	}
}

// Add returns r+o exactly.
func (r Rational) Add(o Rational) (Rational, error) {
	a, ok1 := mulInt(r.Num, o.Den)
	b, ok2 := mulInt(o.Num, r.Den)
	d, ok3 := mulInt(r.Den, o.Den)
	if !ok1 || !ok2 || !ok3 {
		return Rational{}, errors.New("clock: rational addition overflow")
	}
	n, ok := addInt(a, b)
	if !ok {
		return Rational{}, errors.New("clock: rational addition overflow")
	}
	return New(n, d)
}

// Sub returns r-o exactly.
func (r Rational) Sub(o Rational) (Rational, error) {
	return r.Add(Rational{Num: -o.Num, Den: o.Den})
}

// Mul returns r*o exactly.
func (r Rational) Mul(o Rational) (Rational, error) {
	n, ok1 := mulInt(r.Num, o.Num)
	d, ok2 := mulInt(r.Den, o.Den)
	if !ok1 || !ok2 {
		return Rational{}, errors.New("clock: rational multiplication overflow")
	}
	return New(n, d)
}

// Div returns r/o exactly.
func (r Rational) Div(o Rational) (Rational, error) {
	if o.Num == 0 {
		return Rational{}, errors.New("clock: division by zero rational")
	}
	n, ok1 := mulInt(r.Num, o.Den)
	d, ok2 := mulInt(r.Den, o.Num)
	if !ok1 || !ok2 {
		return Rational{}, errors.New("clock: rational division overflow")
	}
	return New(n, d)
}

// Cmp compares exactly, falling back to big integers only on overflow.
func (r Rational) Cmp(o Rational) int {
	a, ok1 := mulInt(r.Num, o.Den)
	b, ok2 := mulInt(o.Num, r.Den)
	if ok1 && ok2 {
		switch {
		case a < b:
			return -1
		case a > b:
			return 1
		default:
			return 0
		}
	}
	ra := new(big.Rat).SetFrac64(r.Num, r.Den)
	rb := new(big.Rat).SetFrac64(o.Num, o.Den)
	return ra.Cmp(rb)
}

// String renders the exact fraction, e.g. "30000/1001" or "25".
func (r Rational) String() string {
	if r.Den == 1 {
		return strconv.FormatInt(r.Num, 10)
	}
	return strconv.FormatInt(r.Num, 10) + "/" + strconv.FormatInt(r.Den, 10)
}

// Float64 is presentation-only. Never use it for cumulative timing.
func (r Rational) Float64() float64 {
	return float64(r.Num) / float64(r.Den)
}

// Parse parses an exact "num/den" or integer "num" fraction. Decimal strings
// are deliberately rejected: 29.97 is not 30000/1001.
func Parse(s string) (Rational, error) {
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, ".eE") {
		return Rational{}, fmt.Errorf("clock: rational %q: decimal notation is not exact; use num/den", s)
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		n, err := strconv.ParseInt(strings.TrimSpace(s[:i]), 10, 64)
		if err != nil {
			return Rational{}, fmt.Errorf("clock: rational %q: bad numerator", s)
		}
		d, err := strconv.ParseInt(strings.TrimSpace(s[i+1:]), 10, 64)
		if err != nil {
			return Rational{}, fmt.Errorf("clock: rational %q: bad denominator", s)
		}
		return New(n, d)
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return Rational{}, fmt.Errorf("clock: rational %q: not an integer or fraction", s)
	}
	return New(n, 1)
}

// SecondsToTicks converts an exact duration in seconds to 90 kHz ticks.
// The result must be integral; a fractional tick is rejected rather than
// rounded, keeping the manifest skew at zero.
func SecondsToTicks(seconds Rational) (int64, error) {
	n, ok := mulInt(seconds.Num, TickRate)
	if !ok || seconds.Den == 0 {
		return 0, errors.New("clock: seconds-to-ticks overflow")
	}
	if n%seconds.Den != 0 {
		return 0, fmt.Errorf("clock: %s s is not representable at %d ticks/s", seconds, TickRate)
	}
	return n / seconds.Den, nil
}

// TicksToSeconds returns ticks/TickRate exactly.
func TicksToSeconds(ticks int64) Rational {
	return Rational{Num: ticks, Den: TickRate}
}

func mulInt(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	if a == math.MinInt64 || b == math.MinInt64 {
		return 0, false
	}
	p := a * b
	if p/b != a {
		return 0, false
	}
	return p, true
}

func addInt(a, b int64) (int64, bool) {
	s := a + b
	if (b > 0 && s < a) || (b < 0 && s > a) {
		return 0, false
	}
	return s, true
}

func gcd(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a < 0 {
		return -a
	}
	return a
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
