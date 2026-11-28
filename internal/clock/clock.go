// Package clock defines the shared sample clock used by the normalizer, the
// segment index and the fan-in stage. Every timestamp is derived from one
// integer rational mapping between the source rate and the relay rate, so two
// independent stages agree on every block boundary without floating point.
package clock

import (
	"fmt"

	"relay/internal/fault"
)

// Rate is a sample rate in hertz.
type Rate int64

// RelayRate is the single rate all representation layers are encoded at.
const RelayRate Rate = 48000

// KeyframeEvery is the anchor spacing in relay frames (100 ms at 48 kHz).
const KeyframeEvery int64 = 4800

// NanosPerSecond is used to express sample positions as wall time.
const NanosPerSecond int64 = 1_000_000_000

// Valid reports whether the rate is usable for conversion.
func (r Rate) Valid() bool { return r > 0 && r <= 768000 }

// Scale maps frame count n from rate r to the relay rate using exact integer
// rounding: floor(n * RelayRate / r). Callers pair Scale calls on cumulative
// totals to obtain drift free block boundaries.
func (r Rate) Scale(n int64) int64 {
	if n <= 0 {
		return 0
	}
	return n * int64(RelayRate) / int64(r)
}

// MapRange maps the input sample range [start, start+count) at rate r to the
// relay rate. The returned range is the difference of two cumulative floor
// mappings, which keeps every boundary identical when stages are chained.
func (r Rate) MapRange(start, count int64) (outStart, outCount int64) {
	if !r.Valid() {
		return 0, 0
	}
	if start < 0 {
		start = 0
	}
	if count < 0 {
		count = 0
	}
	begin := r.Scale(start)
	end := r.Scale(start + count)
	return begin, end - begin
}

// Nanos converts a relay frame position to wall-clock nanoseconds, rounded
// down. Negative positions yield zero.
func Nanos(frame int64) int64 {
	if frame <= 0 {
		return 0
	}
	return frame * NanosPerSecond / int64(RelayRate)
}

// FramesFromNanos converts wall-clock nanoseconds to relay frames, rounded
// down.
func FramesFromNanos(ns int64) int64 {
	if ns <= 0 {
		return 0
	}
	return ns * int64(RelayRate) / NanosPerSecond
}

// Timestamp names one relay frame position and its wall time. Timestamps are
// comparable and must increase strictly across a stream.
type Timestamp struct {
	Frame int64
	Nanos int64
}

// NewTimestamp builds a timestamp for a relay frame.
func NewTimestamp(frame int64) Timestamp {
	return Timestamp{Frame: frame, Nanos: Nanos(frame)}
}

// Anchor reports whether the frame starts a 100 ms keyframe interval.
func (t Timestamp) Anchor() bool {
	return t.Frame >= 0 && t.Frame%KeyframeEvery == 0
}

// String renders the position for logs.
func (t Timestamp) String() string {
	return fmt.Sprintf("frame=%d ns=%d", t.Frame, t.Nanos)
}

// Monotonic tracks the last accepted position and rejects any regression.
// The reader, link and fan-in stages share it so a stale packet is detected
// identically everywhere.
type Monotonic struct {
	started bool
	last    Timestamp
}

// Observe validates that ts does not move backwards. It returns a
// clock_regression fault when it does. Equal timestamps are not regressions;
// the first observation always succeeds.
func (m *Monotonic) Observe(ts Timestamp) error {
	if ts.Frame < 0 {
		return fault.New(fault.ClassInvariant, fault.CodeClockRegression, "clock.observe",
			fmt.Sprintf("negative frame %d", ts.Frame))
	}
	if m.started && ts.Frame < m.last.Frame {
		return fault.New(fault.ClassInvariant, fault.CodeClockRegression, "clock.observe",
			fmt.Sprintf("frame %d after %d", ts.Frame, m.last.Frame)).WithFrame(ts.Frame)
	}
	m.started = true
	m.last = ts
	return nil
}

// Last returns the most recent accepted timestamp.
func (m *Monotonic) Last() (Timestamp, bool) {
	return m.last, m.started
}
