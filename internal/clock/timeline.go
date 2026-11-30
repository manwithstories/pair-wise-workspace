// Package clock defines the shared media time basis (90 kHz) and the
// conversions used by every other package.
package clock

// TicksPerSecond is the MPEG-TS / PES common time base.
const TicksPerSecond int64 = 90000

// MillisPerSecond is the number of milliseconds in one second.
const MillisPerSecond int64 = 1000

// TicksToMillis converts a 90 kHz tick count into milliseconds.
func TicksToMillis(ticks int64) int64 {
	return ticks * MillisPerSecond / TicksPerSecond
}

// TicksToSeconds converts a 90 kHz tick count into fractional seconds.
func TicksToSeconds(ticks int64) float64 {
	return float64(ticks) / float64(TicksPerSecond)
}

// SecondsToTicks converts fractional seconds into 90 kHz ticks, rounding to
// the nearest tick.
func SecondsToTicks(seconds float64) int64 {
	return int64(seconds*float64(TicksPerSecond) + 0.5)
}

// MillisToTicks converts milliseconds into 90 kHz ticks.
func MillisToTicks(millis int64) int64 {
	return millis * TicksPerSecond / MillisPerSecond
}

// DurationTicks computes the tick distance from start to end. Both values must
// already live on an unwrapped monotonic axis; callers must not feed raw
// 33-bit values.
func DurationTicks(start, end int64) int64 {
	return end - start
}
