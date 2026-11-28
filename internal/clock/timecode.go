package clock

import (
	"fmt"
	"strconv"
	"strings"
)

// Timecode is a wall-clock timestamp at a given rate. Drop distinguishes
// semicolon drop-frame notation from colon non-drop notation.
type Timecode struct {
	Hours, Minutes, Seconds, Frames int
	Rate                            FrameRate
	Drop                            bool
}

// ParseTimecode reads HH:MM:SS:FF (non-drop) or HH:MM:SS;FF (drop-frame).
func ParseTimecode(s string, rate FrameRate) (Timecode, error) {
	orig := s
	s = strings.TrimSpace(s)
	drop := false
	switch strings.Count(s, ";") {
	case 0:
	case 1:
		drop = true
		s = strings.Replace(s, ";", ":", 1)
	default:
		return Timecode{}, fmt.Errorf("clock: timecode %q: multiple drop-frame separators", orig)
	}
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return Timecode{}, fmt.Errorf("clock: timecode %q: sign is not allowed", orig)
	}
	parts := strings.Split(s, ":")
	if len(parts) != 4 {
		return Timecode{}, fmt.Errorf("clock: timecode %q: want HH:MM:SS:FF", orig)
	}
	vals := make([]int, 4)
	for i, p := range parts {
		if len(p) == 0 || len(p) > 4 {
			return Timecode{}, fmt.Errorf("clock: timecode %q: field %d has bad width", orig, i+1)
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return Timecode{}, fmt.Errorf("clock: timecode %q: field %d is not a non-negative integer", orig, i+1)
		}
		vals[i] = n
	}
	tc := Timecode{Hours: vals[0], Minutes: vals[1], Seconds: vals[2], Frames: vals[3], Rate: rate, Drop: drop}
	if drop && !rate.DropCapable {
		return Timecode{}, fmt.Errorf("clock: timecode %q: rate %s has no drop-frame scheme", orig, rate)
	}
	if tc.Minutes > 59 || tc.Seconds > 59 {
		return Timecode{}, fmt.Errorf("clock: timecode %q: minutes/seconds exceed 59", orig)
	}
	if tc.Frames >= rate.Nominal {
		return Timecode{}, fmt.Errorf("clock: timecode %q: frame number %d outside 0..%d", orig, tc.Frames, rate.Nominal-1)
	}
	if err := tc.validateDropFrameNumber(); err != nil {
		return Timecode{}, fmt.Errorf("clock: timecode %q: %w", orig, err)
	}
	return tc, nil
}

// skipFrames is the number of frame numbers dropped at each non-tenth
// minute boundary: 2 for the 30 nominal rate, scaling with the rate.
func (r FrameRate) skipFrames() int64 { return int64(r.Nominal / 15) }

func (tc Timecode) validateDropFrameNumber() error {
	if !tc.Drop {
		return nil
	}
	if tc.Seconds == 0 && int64(tc.Frames) < tc.Rate.skipFrames() && tc.Minutes%10 != 0 {
		return fmt.Errorf("frame number %d is dropped at minute boundary %02d", tc.Frames, tc.Minutes)
	}
	return nil
}

func (tc Timecode) droppedFrames() int64 {
	skip := tc.Rate.skipFrames()
	minutes := int64(tc.Hours*60 + tc.Minutes)
	return skip * (minutes - minutes/10)
}

// NominalFrames is the raw count before drop-frame compensation.
func (tc Timecode) NominalFrames() int64 {
	n := int64(tc.Rate.Nominal)
	return (int64(tc.Hours)*3600+int64(tc.Minutes)*60+int64(tc.Seconds))*n + int64(tc.Frames)
}

// FrameNumber converts the timestamp to an absolute frame index at the rate.
func (tc Timecode) FrameNumber() int64 {
	n := tc.NominalFrames()
	if tc.Drop {
		n -= tc.droppedFrames()
	}
	return n
}

// Ticks maps the timestamp onto the shared 90 kHz timeline exactly.
func (tc Timecode) Ticks() (int64, error) {
	return tc.Rate.FrameToTicks(tc.FrameNumber())
}

// FrameNumberToTimecode renders absolute frames back into a timestamp.
// The drop-frame inverse subtracts the skipped labels as the count grows.
func FrameNumberToTimecode(frames int64, rate FrameRate, drop bool) (Timecode, error) {
	if frames < 0 {
		return Timecode{}, fmt.Errorf("clock: negative frame number %d", frames)
	}
	if drop && !rate.DropCapable {
		return Timecode{}, fmt.Errorf("clock: rate %s has no drop-frame scheme", rate)
	}
	nominal := frames
	if drop {
		skip := rate.skipFrames()
		perMin := int64(rate.Nominal*60) - skip
		per10 := int64(rate.Nominal*600) - 9*skip
		d := frames / per10
		m := frames % per10
		nominal += skip * 9 * d
		if m > skip {
			nominal += skip * ((m - skip) / perMin)
		}
	}
	n := int64(rate.Nominal)
	tc := Timecode{Rate: rate, Drop: drop}
	tc.Hours = int(nominal / (3600 * n))
	rem := nominal % (3600 * n)
	tc.Minutes = int(rem / (60 * n))
	rem %= 60 * n
	tc.Seconds = int(rem / n)
	tc.Frames = int(rem % n)
	return tc, nil
}

// String renders the timestamp in canonical notation.
func (tc Timecode) String() string {
	sep := ":"
	if tc.Drop {
		sep = ";"
	}
	return fmt.Sprintf("%02d:%02d:%02d%s%02d", tc.Hours, tc.Minutes, tc.Seconds, sep, tc.Frames)
}

// DurationTicks returns end-start, rejecting reversed or negative spans.
func DurationTicks(start, end Timecode) (int64, error) {
	s, err := start.Ticks()
	if err != nil {
		return 0, err
	}
	e, err := end.Ticks()
	if err != nil {
		return 0, err
	}
	if e < s {
		return 0, fmt.Errorf("clock: reversed span %s -> %s", start, end)
	}
	return e - s, nil
}

// TicksToFrames divides a tick count by the rate's frame duration. The
// division must be exact for a frame-aligned boundary.
func TicksToFrames(ticks int64, rate FrameRate) (int64, error) {
	if rate.TicksPerFrame <= 0 {
		return 0, fmt.Errorf("clock: zero frame duration at %s", rate)
	}
	if ticks < 0 {
		return 0, fmt.Errorf("clock: negative tick count %d", ticks)
	}
	if ticks%rate.TicksPerFrame != 0 {
		return 0, fmt.Errorf("clock: %d ticks is not frame-aligned at %s", ticks, rate)
	}
	return ticks / rate.TicksPerFrame, nil
}
