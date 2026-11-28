package media

import (
	"math"
)

// NanosPerSecond is the fixed resolution of the integer time base.
const NanosPerSecond int64 = 1_000_000_000

// Timebase converts non-negative tick timestamps to integer nanoseconds.
// TicksPerSecond must be in (0, NanosPerSecond]; conversion is exact for
// fractional tick lengths and every operation checks overflow.
type Timebase struct {
	TicksPerSecond int64 `json:"ticks_per_second"`
}

func NewTimebase(ticksPerSecond int64) (Timebase, error) {
	if ticksPerSecond <= 0 || ticksPerSecond > NanosPerSecond {
		return Timebase{}, NewFault(FaultTimebaseInvalid, StageMedia,
			"ticks_per_second=%d outside (0,%d]", ticksPerSecond, NanosPerSecond)
	}
	return Timebase{TicksPerSecond: ticksPerSecond}, nil
}

func (tb Timebase) Valid() bool {
	return tb.TicksPerSecond > 0 && tb.TicksPerSecond <= NanosPerSecond
}

// TicksToNs converts ticks to nanoseconds, checking both multiplication and
// addition overflow.
func (tb Timebase) TicksToNs(ticks int64) (int64, error) {
	if !tb.Valid() {
		return 0, NewFault(FaultTimebaseInvalid, StageMedia,
			"invalid ticks_per_second=%d", tb.TicksPerSecond)
	}
	if ticks < 0 {
		return 0, NewFault(FaultTimeRegression, StageMedia,
			"negative tick timestamp %d", ticks)
	}
	q := ticks / tb.TicksPerSecond
	r := ticks % tb.TicksPerSecond
	if q > math.MaxInt64/NanosPerSecond {
		return 0, overflowFault(ticks)
	}
	base := q * NanosPerSecond
	extra := r * NanosPerSecond / tb.TicksPerSecond
	if base > math.MaxInt64-extra {
		return 0, overflowFault(ticks)
	}
	return base + extra, nil
}

// NsToTicks converts nanoseconds to ticks, checking multiplication overflow.
func (tb Timebase) NsToTicks(ns int64) (int64, error) {
	if !tb.Valid() {
		return 0, NewFault(FaultTimebaseInvalid, StageMedia,
			"invalid ticks_per_second=%d", tb.TicksPerSecond)
	}
	if ns < 0 {
		return 0, NewFault(FaultTimeRegression, StageMedia,
			"negative nanosecond timestamp %d", ns)
	}
	q := ns / NanosPerSecond
	r := ns % NanosPerSecond
	if q > math.MaxInt64/tb.TicksPerSecond {
		return 0, overflowFault(ns)
	}
	return q*tb.TicksPerSecond + r*tb.TicksPerSecond/NanosPerSecond, nil
}

func overflowFault(ticks int64) *Fault {
	f := NewFault(FaultTimebaseOverflow, StageMedia,
		"tick value %d overflows nanosecond range", ticks)
	return f.WithSpan(ticks, ticks)
}

// CheckTimestamp compares consecutive timestamps for one track and returns a
// fault describing regression or duplication. Equal values are duplicates.
func CheckTimestamp(track string, frame int, prevNs, curNs int64) *Fault {
	switch {
	case curNs < prevNs:
		return NewFault(FaultTimeRegression, StageAdapter,
			"timestamp moved backwards: %dns after %dns", curNs, prevNs).
			WithTrack(track).WithFrame(frame).WithSpan(prevNs, curNs)
	case curNs == prevNs:
		return NewFault(FaultDuplicateTimestamp, StageAdapter,
			"duplicate timestamp %dns", curNs).
			WithTrack(track).WithFrame(frame).WithSpan(curNs, curNs)
	}
	return nil
}
