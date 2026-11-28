// Package clock provides exact rational arithmetic for time bases and the
// streaming repair of timestamp wraps and clock drift.
package clock

import "archive/internal/model"

// Norm returns the normalised form of r (den > 0, gcd reduced).
func Norm(r model.Rational) model.Rational {
	if r.Den < 0 {
		r.Num, r.Den = -r.Num, -r.Den
	}
	if r.Num == 0 {
		return model.Rational{Num: 0, Den: 1}
	}
	g := gcd(abs(r.Num), r.Den)
	return model.Rational{Num: r.Num / g, Den: r.Den / g}
}

// Mul multiplies a value by a rational with round-to-nearest, keeping
// full integer precision for values in the timestamp domain.
func MulRat(v int64, r model.Rational) int64 {
	n := v * r.Num
	if n >= 0 {
		return (n + r.Den/2) / r.Den
	}
	return -((-n + r.Den/2) / r.Den)
}

// Cmp compares a and b exactly: -1, 0 or +1.
func Cmp(a, b model.Rational) int {
	l, r := a.Num*b.Den, b.Num*a.Den
	switch {
	case l < r:
		return -1
	case l > r:
		return 1
	}
	return 0
}

// Approx snaps r to the closest rational whose denominator does not
// exceed maxDen, using continued fractions (Stern-Brocot walk).
func Approx(r model.Rational, maxDen int64) model.Rational {
	if r.Den <= 0 || maxDen < 1 {
		return model.Rational{Num: 0, Den: 1}
	}
	num, den := r.Num, r.Den
	// Continued fraction convergents.
	var p0, p1, q0, q1 int64 = 0, 1, 1, 0
	n, d := num, den
	for d != 0 {
		a := n / d
		if q1*a+q0 > maxDen {
			break
		}
		p0, p1 = p1, a*p1+p0
		q0, q1 = q1, a*q1+q0
		n, d = d, n-a*d
	}
	// Best approximation bounded by maxDen between last two convergents.
	if q1 <= maxDen {
		return Norm(model.Rational{Num: p1, Den: q1})
	}
	k := (maxDen - q0) / q1
	return Norm(model.Rational{Num: p0 + k*p1, Den: q0 + k*q1})
}

// Float converts to float64 for thresholds and reporting only.
func Float(r model.Rational) float64 {
	if r.Den == 0 {
		return 0
	}
	return float64(r.Num) / float64(r.Den)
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

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
