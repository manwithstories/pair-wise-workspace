// Package timebase implements the shared rational media clock.
//
// Broadcast pipelines carry timestamps in several rate domains (90 kHz PCR /
// PTS, millisecond wall clocks, emsg boxes, ...). Every track is converted to
// a common 90 kHz tick domain so boundaries can be compared across variants
// without float drift.
package timebase

import (
	"errors"
	"math/big"
)

// TicksPerSecond is the frequency of the shared clock (MPEG-TS 90 kHz).
const TicksPerSecond int64 = 90000

// Clock is an exact rational clock anchored at a source tick rate.
// The zero value is not usable; use New.
type Clock struct {
	rate int64 // source samples per second, e.g. 90000, 1000
}

// New returns a clock whose source timeline runs at rate samples per second.
func New(rate int64) (Clock, error) {
	if rate <= 0 {
		return Clock{}, errors.New("timebase: clock rate must be positive")
	}
	return Clock{rate: rate}, nil
}

// MustNew is New that panics on error.
func MustNew(rate int64) Clock {
	c, err := New(rate)
	if err != nil {
		panic(err)
	}
	return c
}

// Rate returns the source sample rate of the clock.
func (c Clock) Rate() int64 { return c.rate }

// ToShared converts a source-domain timestamp to shared 90 kHz ticks,
// reducing the rational scale exactly before applying it.
func (c Clock) ToShared(src int64) int64 {
	num, den := c.scale()
	// big.Int keeps the product exact for 33-bit PCR/PTS style inputs.
	v := new(big.Int).SetInt64(src)
	v.Mul(v, big.NewInt(num))
	v.Quo(v, big.NewInt(den))
	return v.Int64()
}

// FromShared converts shared ticks back to the clock's source domain.
func (c Clock) FromShared(ticks int64) int64 {
	num, den := c.scale()
	v := new(big.Int).SetInt64(ticks)
	v.Mul(v, big.NewInt(den))
	v.Quo(v, big.NewInt(num))
	return v.Int64()
}

// ToMillis renders shared ticks as whole milliseconds (rounded down).
func ToMillis(ticks int64) int64 { return ticks * 1000 / TicksPerSecond }

// FromMillis maps a millisecond timestamp to shared ticks.
func FromMillis(ms int64) int64 { return ms * TicksPerSecond / 1000 }

// Duration converts a length in shared ticks to seconds as a float,
// used only for HLS EXTINF durations.
func Duration(ticks int64) float64 {
	return float64(ticks) / float64(TicksPerSecond)
}

// Abs returns the absolute tick difference between two boundaries.
func Abs(a, b int64) int64 {
	if a > b {
		return a - b
	}
	return b - a
}

// scale returns the reduced fraction shared/rate.
func (c Clock) scale() (num, den int64) {
	g := gcd(TicksPerSecond, c.rate)
	return TicksPerSecond / g, c.rate / g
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
