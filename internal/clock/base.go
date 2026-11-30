// Package clock defines the single rational time base shared by every
// subsystem of the pipeline. MPEG-TS timestamps are 33-bit values ticking at
// 90 kHz; subtitle and frame timing is expressed either in ticks or in
// seconds. All conversions go through exact rational arithmetic so that
// repeated runs produce bit-identical timelines.
package clock

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	// TicksPerSecond is the MPEG-TS PTS/DTS clock rate.
	TicksPerSecond int64 = 90000
	// WrapTicks is the 33-bit modulus applied to PTS/DTS/PCR base values.
	WrapTicks int64 = 1 << 33
)

// Rat is a normalized rational number. The zero value is 0/1.
type Rat struct {
	N int64
	D int64
}

// NewRat builds a normalized rational. Denominator must be non-zero.
func NewRat(n, d int64) Rat {
	if d == 0 {
		panic("clock: zero denominator")
	}
	if d < 0 {
		n, d = -n, -d
	}
	g := gcd(abs(n), d)
	if g > 1 {
		n /= g
		d /= g
	}
	return Rat{N: n, D: d}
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

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// Add returns r+o.
func (r Rat) Add(o Rat) Rat { return NewRat(r.N*o.D+o.N*r.D, r.D*o.D) }

// Sub returns r-o.
func (r Rat) Sub(o Rat) Rat { return NewRat(r.N*o.D-o.N*r.D, r.D*o.D) }

// Mul returns r*o.
func (r Rat) Mul(o Rat) Rat { return NewRat(r.N*o.N, r.D*o.D) }

// Cmp compares r and o: -1, 0 or 1.
func (r Rat) Cmp(o Rat) int {
	l := r.N * o.D
	rr := o.N * r.D
	switch {
	case l < rr:
		return -1
	case l > rr:
		return 1
	}
	return 0
}

// Float returns the rational as a float64.
func (r Rat) Float() float64 { return float64(r.N) / float64(r.D) }

// Int rounds to the nearest integer, halves away from zero.
func (r Rat) Int() int64 {
	q := r.N / r.D
	rem := r.N % r.D
	if rem == 0 {
		return q
	}
	if r.N > 0 {
		if 2*rem >= r.D {
			q++
		}
	} else if -2*rem >= r.D {
		q--
	}
	return q
}

// IsZero reports whether r is exactly zero.
func (r Rat) IsZero() bool { return r.N == 0 }

// String renders the rational as n/d.
func (r Rat) String() string { return strconv.FormatInt(r.N, 10) + "/" + strconv.FormatInt(r.D, 10) }

// Rate is a frame rate expressed as an exact rational frames-per-second value.
type Rate struct {
	Num int64
	Den int64
}

// Frame rates required by the pipeline.
var (
	Rate24   = Rate{Num: 24, Den: 1}
	Rate25   = Rate{Num: 25, Den: 1}
	Rate30   = Rate{Num: 30, Den: 1}
	Rate2997 = Rate{Num: 30000, Den: 1001} // 29.97 fps
)

// ParseRate accepts "24", "25", "30" or "30000/1001".
func ParseRate(s string) (Rate, error) {
	s = strings.TrimSpace(s)
	var r Rate
	if i := strings.IndexByte(s, '/'); i >= 0 {
		num, err1 := strconv.ParseInt(strings.TrimSpace(s[:i]), 10, 64)
		den, err2 := strconv.ParseInt(strings.TrimSpace(s[i+1:]), 10, 64)
		if err1 != nil || err2 != nil {
			return Rate{}, fmt.Errorf("clock: invalid rate %q", s)
		}
		r = Rate{Num: num, Den: den}
	} else {
		num, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return Rate{}, fmt.Errorf("clock: invalid rate %q", s)
		}
		r = Rate{Num: num, Den: 1}
	}
	if err := r.Validate(); err != nil {
		return Rate{}, err
	}
	return r, nil
}

// Validate checks that the rate is one of the supported broadcast rates.
func (r Rate) Validate() error {
	switch (Rate{Num: r.Num, Den: r.Den}) {
	case Rate24, Rate25, Rate30, Rate2997:
		return nil
	}
	return fmt.Errorf("clock: unsupported frame rate %d/%d (want 24, 25, 30 or 30000/1001)", r.Num, r.Den)
}

// String formats the rate as frames per second.
func (r Rate) String() string {
	if r.Den == 1 {
		return strconv.FormatInt(r.Num, 10)
	}
	return strconv.FormatInt(r.Num, 10) + "/" + strconv.FormatInt(r.Den, 10)
}

// FrameSeconds returns the exact duration of one frame in seconds.
func (r Rate) FrameSeconds() Rat { return NewRat(r.Den, r.Num) }

// FrameTicks returns the exact duration of one frame in 90 kHz ticks.
func (r Rate) FrameTicks() Rat { return NewRat(TicksPerSecond*r.Den, r.Num) }

// Base is the unified timing model: a frame rate, a tick clock and a
// wraparound modulus.
type Base struct {
	Rate   Rate
	TickHz int64
	Wrap   int64
}

// NewBase returns the pipeline time base for a frame rate.
func NewBase(rate Rate) Base {
	return Base{Rate: rate, TickHz: TicksPerSecond, Wrap: WrapTicks}
}

// FrameTicks returns one frame duration in ticks.
func (b Base) FrameTicks() Rat { return b.Rate.FrameTicks() }

// TicksForFrames converts a frame count to ticks using exact rounding.
func (b Base) TicksForFrames(frames int64) int64 {
	return NewRat(frames*TicksPerSecond*b.Rate.Den, b.Rate.Num).Int()
}

// FramesForTicks converts ticks to the nearest frame count.
func (b Base) FramesForTicks(ticks int64) int64 {
	return NewRat(ticks*b.Rate.Num, TicksPerSecond*b.Rate.Den).Int()
}

// Seconds converts ticks to seconds.
func (b Base) Seconds(ticks int64) Rat { return NewRat(ticks, b.TickHz) }

// Ticks converts seconds to ticks with exact rounding.
func (b Base) Ticks(seconds Rat) int64 { return seconds.Mul(NewRat(b.TickHz, 1)).Int() }

// WrapValue reduces an absolute tick value into the 33-bit domain.
func (b Base) WrapValue(ticks int64) int64 {
	m := ticks % b.Wrap
	if m < 0 {
		m += b.Wrap
	}
	return m
}

// Unwrapper expands wrapped 33-bit timestamp sequences into a monotonic
// 90 kHz timeline. Small backward steps are treated as out-of-order packets;
// steps of more than half the modulus are treated as a wrap.
type Unwrapper struct {
	wrap    int64
	offset  int64
	last    int64
	max     int64
	started bool
	wraps   int64
}

// NewUnwrapper returns an unwrapper for the given modulus.
func NewUnwrapper(wrap int64) *Unwrapper {
	if wrap <= 0 {
		wrap = WrapTicks
	}
	return &Unwrapper{wrap: wrap}
}

// Unwrap expands v. The bool result reports whether a wrap boundary was
// crossed by this sample.
func (u *Unwrapper) Unwrap(v int64) (int64, bool) {
	if !u.started {
		u.started = true
		u.last = v
		u.offset = 0
		u.max = v
		return v, false
	}
	wrapped := false
	if delta := v - u.last; delta < -u.wrap/2 {
		u.offset += u.wrap
		u.wraps++
		wrapped = true
	}
	u.last = v
	out := v + u.offset
	if out > u.max {
		u.max = out
	}
	return out, wrapped
}

// Max returns the largest expanded timestamp observed.
func (u *Unwrapper) Max() int64 { return u.max }

// Wraps returns how many wrap boundaries were crossed.
func (u *Unwrapper) Wraps() int64 { return u.wraps }

// Reset discards all state.
func (u *Unwrapper) Reset() { *u = Unwrapper{wrap: u.wrap} }

// PPM converts a relative rate deviation to parts per million, rounded.
func PPM(actual, nominal float64) int64 {
	if nominal == 0 {
		return 0
	}
	return int64(math.Round((actual/nominal - 1) * 1e6))
}
