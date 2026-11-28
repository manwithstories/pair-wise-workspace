package clock

import (
	"fmt"
	"strings"
)

// FrameRate is one of the supported exact frame rates. Drop is a property of
// the timecode notation, not of the rate itself; DropCapable advertises
// whether the rate has a defined drop-frame scheme.
type FrameRate struct {
	Rational
	TicksPerFrame int64
	Nominal       int
	DropCapable   bool
}

// The four required rates. TicksPerFrame is exact at 90 kHz.
var (
	Rate24   = FrameRate{Rational: MustNew(24, 1), TicksPerFrame: 3750, Nominal: 24}
	Rate25   = FrameRate{Rational: MustNew(25, 1), TicksPerFrame: 3600, Nominal: 25}
	Rate30   = FrameRate{Rational: MustNew(30, 1), TicksPerFrame: 3000, Nominal: 30}
	Rate2997 = FrameRate{
		Rational: MustNew(30000, 1001), TicksPerFrame: 3003,
		Nominal: 30, DropCapable: true,
	}
)

// FrameRates lists the required rates in supporting order.
var FrameRates = []FrameRate{Rate24, Rate25, Rate30, Rate2997}

// ParseRate accepts an exact rational label matching a required rate
// ("30000/1001") or an integral one ("24", "25", "30"). Decimal
// approximations such as "29.97" are rejected: they are not the real rate.
func ParseRate(s string) (FrameRate, error) {
	s = strings.TrimSpace(s)
	for _, r := range FrameRates {
		if r.String() == s {
			return r, nil
		}
	}
	if strings.HasPrefix(s, "29.97") || strings.HasPrefix(s, "23.976") {
		return FrameRate{}, fmt.Errorf("clock: %q is a decimal approximation; use 30000/1001", s)
	}
	return FrameRate{}, fmt.Errorf("clock: unsupported frame rate %q (want 24, 25, 30 or 30000/1001)", s)
}

// String returns the canonical exact rate label.
func (r FrameRate) String() string { return r.Rational.String() }

// FrameToTicks maps a frame index at this rate to the shared timeline.
func (r FrameRate) FrameToTicks(frame int64) (int64, error) {
	ticks, ok := mulInt(frame, r.TicksPerFrame)
	if !ok {
		return 0, fmt.Errorf("clock: frame %d at %s overflow", frame, r)
	}
	return ticks, nil
}
