// Package timeline provides the unified time base and error model for the
// fieldpost pipeline. All packages map their local clocks (RTP timestamps,
// capture arrival times, metadata source clocks) onto a single shared
// nanosecond timeline using rational arithmetic so no precision is lost.
package timeline

import "errors"

// Error kinds reported by the pipeline. They are wrapped in OffsetError when
// a byte offset into a capture, index or log file is known.
var (
	// ErrTruncated marks a record or file whose tail is cut short. The
	// valid prefix is retained and processing continues.
	ErrTruncated = errors.New("timeline: truncated tail")
	// ErrCRCMismatch marks a record whose CRC32C does not match its payload.
	ErrCRCMismatch = errors.New("timeline: crc32c mismatch")
	// ErrIndexBounds marks an index entry pointing outside the capture.
	ErrIndexBounds = errors.New("timeline: index offset out of bounds")
	// ErrIndexIncomplete marks an index whose tail is not fully written.
	ErrIndexIncomplete = errors.New("timeline: incomplete index")
	// ErrUnrecoverable marks a packet group FEC could not rebuild. The
	// corresponding time hole is preserved, never silently filled.
	ErrUnrecoverable = errors.New("timeline: unrecoverable packet loss")
	// ErrLateEvent marks an event arriving after the shared watermark has
	// passed its allowed lateness; it is diverted to quarantine.
	ErrLateEvent = errors.New("timeline: event past allowed lateness")
	// ErrCommitVerify marks a WAL or commit checksum failure.
	ErrCommitVerify = errors.New("timeline: wal/commit verification failed")
	// ErrMediaHalt marks media that cannot continue; the existing commit
	// is preserved and the process exits with code 3.
	ErrMediaHalt = errors.New("timeline: media cannot continue")
	// ErrRecordTooLarge marks a record exceeding the 8 MiB limit.
	ErrRecordTooLarge = errors.New("timeline: record exceeds 8 MiB limit")
)

// OffsetError attaches a byte offset to one of the error kinds above.
type OffsetError struct {
	Kind   error
	Offset int64
	Note   string
}

func (e *OffsetError) Error() string {
	return e.Kind.Error() + " at offset " + itoa(e.Offset) + noteSuffix(e.Note)
}

func (e *OffsetError) Unwrap() error { return e.Kind }

func noteSuffix(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// Rational is an exact fraction used for clock-rate conversions.
type Rational struct {
	Num int64
	Den int64
}

// Mul applies the rational to v, rounding to nearest. v must be small enough
// that v*Num does not overflow int64; all pipeline values satisfy this.
func (r Rational) Mul(v int64) int64 {
	p := v * r.Num
	if p >= 0 {
		return (p + r.Den/2) / r.Den
	}
	return (p - r.Den/2) / r.Den
}

// ClockMap maps extended (unwrap-handled) source-clock ticks onto the shared
// nanosecond timeline. The anchor pairs one source tick with its timeline
// position; rate converts tick deltas to nanoseconds.
type ClockMap struct {
	AnchorSrc int64
	AnchorNs  int64
	Rate      Rational // nanoseconds per source tick
}

// Map converts an extended source tick to shared nanoseconds.
func (m ClockMap) Map(src int64) int64 {
	return m.AnchorNs + m.Rate.Mul(src - m.AnchorSrc)
}

// ExtendSeq32 unwraps a 32-bit RTP timestamp near a reference extended value.
func ExtendSeq32(ref int64, v uint32) int64 {
	base := ref &^ 0xFFFFFFFF
	d := int64(v) - (ref & 0xFFFFFFFF)
	switch {
	case d > 1<<31:
		return base + int64(v) - 1<<32
	case d < -(1 << 31):
		return base + int64(v) + 1<<32
	default:
		return base + int64(v)
	}
}

// ExtendSeq16 unwraps a 16-bit RTP sequence number near a reference.
func ExtendSeq16(ref int64, v uint16) int64 {
	d := int64(v) - (ref & 0xFFFF)
	switch {
	case d > 1<<15:
		return ref + d - 1<<16
	case d < -(1 << 15):
		return ref + d + 1<<16
	default:
		return ref + d
	}
}

// MapSenderReport builds a ClockMap from an RTCP Sender Report anchor: the
// NTP wall-clock time (as nanoseconds on the shared timeline) paired with the
// RTP timestamp it corresponds to, and the track's RTP clock rate in Hz.
func MapSenderReport(ntpNs int64, rtpTS uint32, clockRateHz int64) ClockMap {
	return ClockMap{
		AnchorSrc: int64(rtpTS),
		AnchorNs:  ntpNs,
		Rate:      Rational{Num: 1_000_000_000, Den: clockRateHz},
	}
}
