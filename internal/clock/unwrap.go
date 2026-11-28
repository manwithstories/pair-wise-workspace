package clock

// Unwrapper converts per-day timecode frame indices into an absolute frame
// counter, resolving 24-hour midnight wraps in both directions. Negative
// absolute offsets are supported: frames before the first observed label
// unwrap to negative values without any floating point involvement.
type Unwrapper struct {
	framesPerDay int64
	day          int64
	prev         int64
	started      bool
}

// NewUnwrapper builds an Unwrapper for the given rate and drop-frame mode.
func NewUnwrapper(fps Rational, drop bool) *Unwrapper {
	return &Unwrapper{framesPerDay: FramesPerDay(fps, drop)}
}

// Unwrap maps a raw per-day frame index (as parsed from a timecode) to an
// absolute frame index. A jump of more than half a day forward is treated as
// a wrap to the previous day; more than half a day backward as a wrap to the
// next day.
func (u *Unwrapper) Unwrap(frame int64) int64 {
	if !u.started {
		u.started = true
		u.prev = frame
		return u.day*u.framesPerDay + frame
	}
	half := u.framesPerDay / 2
	switch delta := frame - u.prev; {
	case delta > half:
		u.day--
	case delta < -half:
		u.day++
	}
	u.prev = frame
	return u.day*u.framesPerDay + frame
}

// Day returns the current wrap count (negative when unwrapped backwards).
func (u *Unwrapper) Day() int64 { return u.day }

// SeekDay presets the wrap count, e.g. when resuming mid-stream from a
// checkpoint where the day of the next label is already known.
func (u *Unwrapper) SeekDay(day int64) { u.day = day }
