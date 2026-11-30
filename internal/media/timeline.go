// Package media provides a unified signed-nanosecond time base for
// mapping per-track codec clocks (90 kHz video, 48 kHz audio) onto a
// common timeline, with explicit wrap handling and error preservation.
package media

import "fmt"

// Nanosecond-scale constants.
const (
	NsPerSecond = int64(1_000_000_000)
	NsPerMs     = int64(1_000_000)
)

// Timestamp is a point on the unified timeline. An undecidable timestamp
// keeps its error reason and is never silently zeroed.
type Timestamp struct {
	Ns    int64
	Valid bool
	Err   string
}

// OK builds a valid timestamp.
func OK(ns int64) Timestamp { return Timestamp{Ns: ns, Valid: true} }

// Bad builds an invalid timestamp preserving the reason.
func Bad(reason string) Timestamp { return Timestamp{Valid: false, Err: reason} }

func (t Timestamp) String() string {
	if !t.Valid {
		return "invalid(" + t.Err + ")"
	}
	return fmt.Sprintf("%dns", t.Ns)
}

// Clock converts a wrapping codec clock (e.g. RTP 32-bit timestamps at
// 90 kHz or 48 kHz) into signed nanoseconds on the unified time base.
// The first observed tick anchors at offsetNs, so non-zero starts are
// preserved rather than normalised to zero.
type Clock struct {
	Rate     uint32 // ticks per second, e.g. 90000 or 48000
	Bits     uint   // counter width, 32 for RTP
	offsetNs int64  // unified-time position of the first observed tick
	base     uint64 // high bits accumulated across wraps
	anchor   uint64 // extended tick of the first observation
	last     uint32 // last raw tick seen
	started  bool
	wraps    uint64
}

// NewClock creates a clock; offsetNs is the unified-time origin assigned
// to the first observed raw tick (non-zero starts are supported).
func NewClock(rate uint32, bits uint, offsetNs int64) *Clock {
	if bits == 0 || bits > 32 {
		bits = 32
	}
	return &Clock{Rate: rate, Bits: bits, offsetNs: offsetNs}
}

// Anchor pins the clock to the archive manifest: raw tick corresponds to
// unified time ns (RTCP-style epoch mapping carried by the manifest).
func (c *Clock) Anchor(raw uint32, ns int64) {
	ext := c.Extend(raw)
	c.anchor = ext
	c.offsetNs = ns
}

// Wraps reports how many counter wraps have been observed.
func (c *Clock) Wraps() uint64 { return c.wraps }

// Extend maps a raw tick to a monotonically extended 64-bit tick count,
// detecting forward and backward wraps using the half-range rule.
func (c *Clock) Extend(raw uint32) uint64 {
	mod := uint64(1) << c.Bits
	half := mod / 2
	if !c.started {
		c.started = true
		c.last = raw
		c.anchor = uint64(raw)
		return c.anchor
	}
	diff := int64(raw) - int64(c.last)
	switch {
	case diff < 0 && uint64(-diff) > half:
		// forward wrap: raw jumped from near max to near zero
		c.base += mod
		c.wraps++
	case diff > 0 && uint64(diff) > half:
		// backward wrap (late packet from previous cycle)
		if c.base >= mod {
			c.base -= mod
		}
		c.wraps++
	}
	c.last = raw
	return c.base | uint64(raw)
}

// ToNs converts a raw tick to the unified signed-nanosecond base.
func (c *Clock) ToNs(raw uint32) Timestamp {
	if c.Rate == 0 {
		return Bad("clock rate is zero")
	}
	ext := c.Extend(raw)
	rel := int64(ext) - int64(c.anchor)
	return OK(c.offsetNs + rel*NsPerSecond/int64(c.Rate))
}

// SyncError reports the absolute end-to-end offset between two tracks on
// the common base. Undecidable inputs propagate their reason into Err.
func SyncError(a, b Timestamp) Timestamp {
	if !a.Valid {
		return Bad("track a: " + a.Err)
	}
	if !b.Valid {
		return Bad("track b: " + b.Err)
	}
	d := a.Ns - b.Ns
	if d < 0 {
		d = -d
	}
	return OK(d)
}
