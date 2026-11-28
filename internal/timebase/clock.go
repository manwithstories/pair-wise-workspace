// Package timebase provides the single time model used by every RelayForge
// stage. All instants and durations are integer nanoseconds so that a decimal
// HLS duration or a DASH tick never accumulates binary floating point error.
package timebase

import (
	"errors"
	"fmt"
	"math/bits"
	"strings"
)

// Stage names the pipeline phase that produced an error. Keeping it structured
// (instead of free text) lets the CLI group and count faults deterministically.
type Stage string

const (
	StageParse   Stage = "parse"
	StageIndex   Stage = "index"
	StageAlign   Stage = "align"
	StageWrite   Stage = "write"
	StageFlow    Stage = "flow"
	StageDAG     Stage = "dag"
	StageArgs    Stage = "args"
	StageInput   Stage = "input"
	StageCatalog Stage = "catalog"
)

// Fault is the unified error model shared by manifest, align, flow and dag.
// Track, Rendition, Segment and Stage are filled in as far as the failing
// layer knows them; downstream code may enrich them with Wrap. The zero value
// is a usable Fault with an empty subject.
type Fault struct {
	Stage     Stage  `json:"stage"`
	Track     string `json:"track,omitempty"`
	Rendition string `json:"rendition,omitempty"`
	Segment   int64  `json:"segment,omitempty"`
	Code      string `json:"code"`
	Detail    string `json:"detail,omitempty"`
	Err       error  `json:"-"`
}

// New builds a Fault without an underlying error.
func New(stage Stage, code, format string, args ...any) *Fault {
	return &Fault{Stage: stage, Code: code, Detail: fmt.Sprintf(format, args...)}
}

// Wrap attaches stage/code context to an existing error. It preserves the
// chain so errors.Is/errors.As keep working.
func Wrap(err error, stage Stage, code, format string, args ...any) *Fault {
	if err == nil {
		return nil
	}
	return &Fault{Stage: stage, Code: code, Detail: fmt.Sprintf(format, args...), Err: err}
}

// WithLocation records the track/rendition/segment a fault belongs to. It
// returns a copy so shared sentinel faults are never mutated.
func (f *Fault) WithLocation(track, rendition string, segment int64) *Fault {
	if f == nil {
		return nil
	}
	cp := *f
	if track != "" {
		cp.Track = track
	}
	if rendition != "" {
		cp.Rendition = rendition
	}
	if segment != 0 {
		cp.Segment = segment
	}
	return &cp
}

// Error renders a stable, single-line summary. Output must not depend on map
// iteration or time, because demo mode compares repeated runs byte for byte.
func (f *Fault) Error() string {
	var b strings.Builder
	b.WriteString(string(f.Stage))
	b.WriteString("[")
	b.WriteString(f.Code)
	b.WriteString("]")
	if f.Track != "" {
		b.WriteString(" track=")
		b.WriteString(f.Track)
	}
	if f.Rendition != "" {
		b.WriteString(" rendition=")
		b.WriteString(f.Rendition)
	}
	if f.Segment != 0 {
		fmt.Fprintf(&b, " segment=%d", f.Segment)
	}
	if f.Detail != "" {
		b.WriteString(": ")
		b.WriteString(f.Detail)
	}
	if f.Err != nil {
		if f.Detail != "" {
			b.WriteString(": ")
		}
		b.WriteString(f.Err.Error())
	}
	return b.String()
}

// Unwrap exposes the wrapped error for errors.Is / errors.As.
func (f *Fault) Unwrap() error { return f.Err }

// IsFault reports whether err (or anything it wraps) is a *Fault.
func IsFault(err error) bool {
	var f *Fault
	return errors.As(err, &f)
}

// Instant is a point on the media timeline in integer nanoseconds. Negative
// values are legal (DASH presentationTimeOffset / HLS negative start offsets).
type Instant int64

// Duration is an interval length in integer nanoseconds. It is always >= 0
// for parsed media; constructors reject negative input.
type Duration int64

// Nanoseconds per second, and helper constants for exact tick conversion.
const (
	NanosPerSecond Instant = 1_000_000_000
	NanosPerMilli  Instant = 1_000_000
)

// Milliseconds returns d rounded to the nearest millisecond, half away from
// zero. Reporting uses this; parsing never does.
func (d Duration) Milliseconds() int64 {
	if d < 0 {
		return -int64((-d + Duration(NanosPerMilli)/2) / Duration(NanosPerMilli))
	}
	return int64((d + Duration(NanosPerMilli)/2) / Duration(NanosPerMilli))
}

// Seconds returns the duration as a float64 for HLS EXTINF encoding. Callers
// must only use the result for display/writing, never for accumulation.
func (d Duration) Seconds() float64 { return float64(d) / float64(NanosPerSecond) }

// String prints the duration with up to nine decimal places, trimmed.
func (d Duration) String() string {
	return fmt.Sprintf("%d.%09d", int64(d)/int64(NanosPerSecond), abs64(int64(d)%int64(NanosPerSecond)))
}

// Abs returns the absolute value of i as a Duration.
func Abs(i Instant) Duration {
	if i < 0 {
		return Duration(-i)
	}
	return Duration(i)
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// ParseDecimalSeconds converts a decimal-seconds literal such as "6.006" or
// "6" into exact integer nanoseconds without going through float64. It accepts
// at most nine fractional digits; additional digits are a hard error because
// silently rounding would let a timeline drift. The literal must be
// non-negative and contain only digits with a single optional '.'.
func ParseDecimalSeconds(lit string) (Duration, error) {
	if lit == "" {
		return 0, New(StageParse, "duration-empty", "empty duration literal")
	}
	intPart := lit
	fracPart := ""
	if dot := strings.IndexByte(lit, '.'); dot >= 0 {
		intPart, fracPart = lit[:dot], lit[dot+1:]
		if strings.IndexByte(fracPart, '.') >= 0 {
			return 0, New(StageParse, "duration-format", "multiple decimal points in %q", lit)
		}
	}
	if intPart == "" {
		intPart = "0"
	}
	if !allDigits(intPart) || !allDigits(fracPart) {
		return 0, New(StageParse, "duration-format", "non-numeric duration %q", lit)
	}
	if len(fracPart) > 9 {
		return 0, New(StageParse, "duration-precision",
			"duration %q has %d fractional digits, maximum is 9", lit, len(fracPart))
	}
	var secs int64
	for i := 0; i < len(intPart); i++ {
		d := int64(intPart[i] - '0')
		if secs > (1<<62)/10 {
			return 0, New(StageParse, "duration-overflow", "duration %q overflows int64 nanoseconds", lit)
		}
		secs = secs*10 + d
	}
	var nanos int64
	for i := 0; i < len(fracPart); i++ {
		nanos = nanos*10 + int64(fracPart[i]-'0')
	}
	for i := len(fracPart); i < 9; i++ {
		nanos *= 10
	}
	if secs > (1<<63-1-nanos)/int64(NanosPerSecond) {
		return 0, New(StageParse, "duration-overflow", "duration %q overflows int64 nanoseconds", lit)
	}
	return Duration(secs*int64(NanosPerSecond) + nanos), nil
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// FromTicks converts an integer tick count at the given timescale into exact
// nanoseconds. A zero timescale is rejected: without it the tick unit is
// undefined and any conversion would be a guess. The conversion rounds half
// away from zero to the nearest nanosecond so remaining error stays below
// 0.5 ns regardless of timescale.
func FromTicks(ticks, timescale int64) (Duration, error) {
	if timescale <= 0 {
		return 0, New(StageParse, "timescale-invalid", "timescale must be positive, got %d", timescale)
	}
	if ticks < 0 {
		return 0, New(StageParse, "ticks-negative", "tick count must be non-negative, got %d", ticks)
	}
	if ticks > (1<<62)/int64(NanosPerSecond) {
		return 0, New(StageParse, "ticks-overflow", "tick count %d overflows nanoseconds", ticks)
	}
	whole := ticks / timescale
	rem := ticks % timescale
	if whole > (1<<63-1-int64(NanosPerSecond))/int64(NanosPerSecond) {
		return 0, New(StageParse, "ticks-overflow", "tick count %d overflows nanoseconds", ticks)
	}
	ns := whole * int64(NanosPerSecond)
	// rem*NanosPerSecond may overflow; split as rem/timescale would be 0, so
	// compute with big-free scaling: nanos = rem * 1e9 / timescale.
	if rem != 0 {
		ns += int64(mulDiv(rem, timescale))
	}
	return Duration(ns), nil
}

// mulDiv computes round(rem * nsPerSecond / timescale) for the fractional
// part of a tick conversion. FromTicks guarantees rem <= ticks <= 2^62/1e9, so
// rem*1e9 stays below 2^62 and the 128-bit multiply's high limb is zero; the
// helper still uses math/bits so the invariant is enforced rather than assumed.
func mulDiv(rem, timescale int64) Duration {
	hi, lo := bits.Mul64(uint64(rem), uint64(NanosPerSecond))
	if hi != 0 {
		// Unreachable given the caller's bound; keep the guard explicit.
		panic("timebase: tick remainder scaling overflow")
	}
	// Round half away from zero: add timescale/2 before dividing.
	half := uint64(timescale) / 2
	q, _ := bits.Div64(0, lo+half, uint64(timescale))
	return Duration(q)
}

// Slot is a closed-open interval [Start, End) used by alignment. Slot equality
// is exact; tolerance is applied only by callers, never by changing Start.
type Slot struct {
	Start Instant
	End   Instant
}

// Len returns End-Start. Negative-length slots are invalid; callers must
// validate before constructing one.
func (s Slot) Len() Duration { return Duration(s.End - s.Start) }

// DeltaFrom returns the signed offset of s.Start relative to other.Start.
func (s Slot) DeltaFrom(other Slot) Instant { return s.Start - other.Start }

// Between reports the absolute gap in nanoseconds between the two slot starts.
func (s Slot) Between(other Slot) Duration { return Abs(s.Start - other.Start) }
