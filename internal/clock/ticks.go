// Package clock provides the rational tick time base shared by all archivist
// subsystems. Every timestamp is an integer number of ticks on a fixed
// rational time base, so conversions are exact whenever the source resolution
// divides Timescale and deterministically rounded otherwise.
package clock

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"
)

// Timescale is the number of ticks per second. 90000 is the audio/video clock
// rate used by MPEG-TS and is divisible by common frame and millisecond rates.
const Timescale int64 = 90000

var (
	// ErrOverflow reports a conversion that cannot be represented in Ticks.
	ErrOverflow = errors.New("clock: tick overflow")
	// ErrInvalidConversion reports a malformed rational conversion.
	ErrInvalidConversion = errors.New("clock: invalid conversion")
	// ErrRegression reports a timestamp that moves backwards.
	ErrRegression = errors.New("clock: timestamp regression")
	// ErrInexact reports an exact conversion with a non-zero remainder.
	ErrInexact = errors.New("clock: conversion is not exact")
	// ErrInvalidTimecode reports a malformed timestamp string.
	ErrInvalidTimecode = errors.New("clock: invalid timecode")
)

// Ticks is an integer tick count on the archivist global time base.
type Ticks int64

// Range is a half-open time range [Start, End).
type Range struct {
	Start Ticks
	End   Ticks
}

// Valid reports whether the range is ordered and non-negative.
func (r Range) Valid() bool {
	return r.Start >= 0 && r.End >= r.Start
}

// Duration returns End-Start. The caller must have checked validity.
func (r Range) Duration() Ticks { return r.End - r.Start }

func (t Ticks) String() string {
	return fmt.Sprintf("%d@%d", int64(t), Timescale)
}

// FromRational converts num/den seconds to ticks, rounding halves up. Both
// values must be non-negative and den must be positive.
func FromRational(num, den int64) (Ticks, error) {
	return fromRational(num, den, false)
}

// FromRationalExact is FromRational but rejects conversions with a remainder.
func FromRationalExact(num, den int64) (Ticks, error) {
	return fromRational(num, den, true)
}

func fromRational(num, den int64, exact bool) (Ticks, error) {
	if num < 0 || den <= 0 {
		return 0, fmt.Errorf("%w: %d/%d", ErrInvalidConversion, num, den)
	}
	if num == 0 {
		return 0, nil
	}
	hi, lo := bits.Mul64(uint64(num), uint64(Timescale))
	ud := uint64(den)
	if hi >= ud {
		return 0, fmt.Errorf("%w: %d*%d/%d", ErrOverflow, num, Timescale, den)
	}
	q, r := bits.Div64(hi, lo, ud)
	if exact && r != 0 {
		return 0, fmt.Errorf("%w: %d/%d", ErrInexact, num, den)
	}
	if !exact && r != 0 && r >= ud-r {
		q++
	}
	if q > math.MaxInt64 {
		return 0, fmt.Errorf("%w: %d/%d", ErrOverflow, num, den)
	}
	return Ticks(q), nil
}

// FromNanos converts a non-negative nanosecond count to ticks, rounding halves
// up. This is the bridge for ISO BMFF and SEI media times.
func FromNanos(ns int64) (Ticks, error) {
	return FromRational(ns, 1_000_000_000)
}

// FromMillis converts a non-negative millisecond count to ticks.
func FromMillis(ms int64) (Ticks, error) {
	return FromRationalExact(ms, 1000)
}

// FromSamples converts a sample count at the given timescale to ticks.
func FromSamples(samples, timescale int64) (Ticks, error) {
	if timescale <= 0 {
		return 0, fmt.Errorf("%w: timescale %d", ErrInvalidConversion, timescale)
	}
	return FromRational(samples, timescale)
}

// AddChecked adds two non-negative ticks and reports overflow.
func AddChecked(a, b Ticks) (Ticks, error) {
	if a < 0 || b < 0 {
		return 0, fmt.Errorf("%w: negative operand %d+%d", ErrInvalidConversion, a, b)
	}
	if a > Ticks(math.MaxInt64)-b {
		return 0, fmt.Errorf("%w: %d+%d", ErrOverflow, a, b)
	}
	return a + b, nil
}

// ParseTimecode parses [[HH:]MM:]SS[.fff] or the same with a comma fraction
// separator (SRT). One to nine fractional digits are accepted and converted as
// an exact rational so no precision is silently dropped.
func ParseTimecode(raw string) (Ticks, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("%w: empty", ErrInvalidTimecode)
	}
	var frac string
	if i := strings.LastIndexAny(s, ".,"); i >= 0 {
		frac = s[i+1:]
		s = s[:i]
		if frac == "" || len(frac) > 9 {
			return 0, fmt.Errorf("%w: %q", ErrInvalidTimecode, raw)
		}
	}
	parts := strings.Split(s, ":")
	if len(parts) > 3 {
		return 0, fmt.Errorf("%w: %q", ErrInvalidTimecode, raw)
	}
	var whole int64
	for i, p := range parts {
		n, err := parseDigits(p)
		if err != nil {
			if errors.Is(err, strconv.ErrRange) {
				return 0, fmt.Errorf("%w: %q", ErrOverflow, raw)
			}
			return 0, fmt.Errorf("%w: %q", ErrInvalidTimecode, raw)
		}
		// Sub-components of a multi-part timecode must be < 60.
		if len(parts) > 1 && i > 0 && n >= 60 {
			return 0, fmt.Errorf("%w: component %q out of range", ErrInvalidTimecode, p)
		}
		whole, err = mulAddChecked(whole, 60, n)
		if err != nil {
			return 0, fmt.Errorf("%w: %q", ErrOverflow, raw)
		}
	}
	var fracNum, fracDen int64 = 0, 1
	if frac != "" {
		n, err := parseDigits(frac)
		if err != nil {
			if errors.Is(err, strconv.ErrRange) {
				return 0, fmt.Errorf("%w: %q", ErrOverflow, raw)
			}
			return 0, fmt.Errorf("%w: %q", ErrInvalidTimecode, raw)
		}
		fracNum, fracDen = n, pow10(len(frac))
	}
	// Total seconds = whole + fracNum/fracDen.
	secNum, err := mulAddChecked(whole, fracDen, fracNum)
	if err != nil {
		return 0, fmt.Errorf("%w: %q", ErrOverflow, raw)
	}
	return FromRational(secNum, fracDen)
}

func parseDigits(s string) (int64, error) {
	if s == "" {
		return 0, strconv.ErrSyntax
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, strconv.ErrSyntax
		}
	}
	return strconv.ParseInt(s, 10, 64)
}

func pow10(n int) int64 {
	v := int64(1)
	for i := 0; i < n; i++ {
		v *= 10
	}
	return v
}

func mulAddChecked(a, b, c int64) (int64, error) {
	if a < 0 || b < 0 || c < 0 {
		return 0, ErrInvalidConversion
	}
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	if hi != 0 || lo > math.MaxInt64-uint64(c) {
		return 0, ErrOverflow
	}
	return int64(lo) + c, nil
}

// Cursor enforces monotonically non-decreasing ticks inside one track.
type Cursor struct {
	last    Ticks
	started bool
}

// Advance records t and returns ErrRegression if it moves backwards.
func (c *Cursor) Advance(t Ticks) error {
	if t < 0 {
		return fmt.Errorf("%w: negative %d", ErrInvalidConversion, t)
	}
	if c.started && t < c.last {
		return fmt.Errorf("%w: %d after %d", ErrRegression, t, c.last)
	}
	c.last = t
	c.started = true
	return nil
}

// Last returns the most recently accepted timestamp.
func (c *Cursor) Last() (Ticks, bool) { return c.last, c.started }

// Reset clears the cursor.
func (c *Cursor) Reset() { c.last, c.started = 0, false }
