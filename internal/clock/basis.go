// Package clock maps node clocks, SMPTE timecodes and PTS onto an exact
// rational program timeline. All arithmetic is rational so negative offsets
// and midnight wraps accumulate no floating point error.
package clock

import (
	"fmt"
	"strconv"
	"strings"
)

// Rational is an exact rational number in lowest terms with a positive
// denominator.
type Rational struct {
	Num int64
	Den int64
}

// R returns num/den reduced to lowest terms.
func R(num, den int64) Rational {
	if den == 0 {
		panic("clock: zero denominator")
	}
	if den < 0 {
		num, den = -num, -den
	}
	g := gcd(abs(num), den)
	return Rational{num / g, den / g}
}

func gcd(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// Add returns r + o.
func (r Rational) Add(o Rational) Rational { return R(r.Num*o.Den+o.Num*r.Den, r.Den*o.Den) }

// Sub returns r - o.
func (r Rational) Sub(o Rational) Rational { return R(r.Num*o.Den-o.Num*r.Den, r.Den*o.Den) }

// Mul returns r * o.
func (r Rational) Mul(o Rational) Rational { return R(r.Num*o.Num, r.Den*o.Den) }

// Cmp returns -1, 0 or 1 comparing r to o.
func (r Rational) Cmp(o Rational) int {
	l, rr := r.Num*o.Den, o.Num*r.Den
	switch {
	case l < rr:
		return -1
	case l > rr:
		return 1
	}
	return 0
}

// Abs returns |r|.
func (r Rational) Abs() Rational {
	if r.Num < 0 {
		return R(-r.Num, r.Den)
	}
	return r
}

// Float converts to float64 for display and HLS EXTINF output only.
func (r Rational) Float() float64 { return float64(r.Num) / float64(r.Den) }

func (r Rational) String() string { return fmt.Sprintf("%d/%d", r.Num, r.Den) }

// Supported frame rates.
var (
	FPS24   = R(24, 1)
	FPS25   = R(25, 1)
	FPS30   = R(30, 1)
	FPS2997 = R(30000, 1001)
)

// Error is the shared error record carried by every subsystem: the node and
// track that produced it, an offset (program-time or byte offset, as a
// rational) and a stable machine-readable code.
type Error struct {
	Node   string
	Track  string
	Offset Rational
	Code   string
	Detail string
}

// Timecode is a parsed SMPTE timecode as a frame index within its day.
type Timecode struct {
	Frame int64
	FPS   Rational
	Drop  bool
}

// nominalFPS is the integer label rate used for timecode counting
// (30000/1001 labels at 30).
func nominalFPS(fps Rational) int64 { return (fps.Num + fps.Den - 1) / fps.Den }

// FramesPerDay returns the number of timecode labels in a 24-hour wrap cycle.
func FramesPerDay(fps Rational, drop bool) int64 {
	nom := nominalFPS(fps)
	total := int64(24*60*60) * nom
	if drop {
		if nom != 30 {
			panic("clock: drop-frame only defined for 30 fps labels")
		}
		total -= 2 * (1440 - 144) // 2 labels dropped per minute except every 10th
	}
	return total
}

// ParseTimecode parses "HH:MM:SS:FF" (non-drop) or "HH:MM:SS;FF" (drop-frame)
// into a frame index within the day. Hours must be below 24.
func ParseTimecode(s string, fps Rational) (Timecode, error) {
	drop := strings.Contains(s, ";")
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == ':' || r == ';' })
	if len(parts) != 4 {
		return Timecode{}, fmt.Errorf("clock: malformed timecode %q", s)
	}
	v := make([]int64, 4)
	for i, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			return Timecode{}, fmt.Errorf("clock: malformed timecode %q: %v", s, err)
		}
		v[i] = n
	}
	h, m, sec, f := v[0], v[1], v[2], v[3]
	nom := nominalFPS(fps)
	switch {
	case h < 0 || h >= 24 || m < 0 || m >= 60 || sec < 0 || sec >= 60:
		return Timecode{}, fmt.Errorf("clock: timecode %q out of range", s)
	case f < 0 || f >= nom:
		return Timecode{}, fmt.Errorf("clock: frame %d out of range for %d fps", f, nom)
	}
	if drop && nom != 30 {
		return Timecode{}, fmt.Errorf("clock: drop-frame unsupported at %d fps", nom)
	}
	frame := ((h*60+m)*60+sec)*nom + f
	if drop {
		if sec == 0 && f < 2 && m%10 != 0 {
			return Timecode{}, fmt.Errorf("clock: %q is a dropped frame label", s)
		}
		totalMin := h*60 + m
		frame -= 2 * (totalMin - totalMin/10)
	}
	return Timecode{Frame: frame, FPS: fps, Drop: drop}, nil
}

// FormatTimecode converts a per-day frame index back to a timecode string,
// wrapping into the day. Negative frames wrap into the previous day.
func FormatTimecode(frame int64, fps Rational, drop bool) string {
	fpd := FramesPerDay(fps, drop)
	frame %= fpd
	if frame < 0 {
		frame += fpd
	}
	nom := nominalFPS(fps)
	var h, m, sec, f int64
	if drop {
		const block = 17982 // frames per 10 minutes at 30fps DF
		d := frame / block
		r := frame % block
		var totalMin, fr int64
		if r < 1800 {
			totalMin, fr = d*10, r
		} else {
			r -= 1800
			totalMin, fr = d*10+1+r/1798, r%1798+2
		}
		h, m = totalMin/60, totalMin%60
		sec, f = fr/30, fr%30
	} else {
		h = frame / (3600 * nom)
		frame %= 3600 * nom
		m = frame / (60 * nom)
		frame %= 60 * nom
		sec = frame / nom
		f = frame % nom
	}
	sep := ":"
	if drop {
		sep = ";"
	}
	return fmt.Sprintf("%02d:%02d:%02d%s%02d", h, m, sec, sep, f)
}

// FrameDuration is the exact duration of one frame at the given rate.
func FrameDuration(fps Rational) Rational { return R(fps.Den, fps.Num) }

// FrameToTime maps an absolute frame index to exact program seconds.
func FrameToTime(frame int64, fps Rational) Rational {
	return R(frame, 1).Mul(FrameDuration(fps))
}
