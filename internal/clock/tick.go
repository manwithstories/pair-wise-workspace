// Package clock implements integer-rational PTS conversion and the
// pipeline's unified error model.
//
// All time arithmetic is performed on exact integers: a time base is a
// rational rate Num/Den expressed in ticks per second. Conversions never
// use floating point and use a fixed half-up rounding rule (ties away from
// zero). Overflow is reported through Error instead of wrapping.
package clock

import (
	"errors"
	"fmt"
	"math/big"
	"math/bits"
)

// Phase identifies the pipeline stage that produced an error.
type Phase string

const (
	PhaseManifest   Phase = "manifest"
	PhaseClock      Phase = "clock"
	PhaseDecode     Phase = "decode"
	PhaseTimeline   Phase = "timeline"
	PhaseRender     Phase = "render"
	PhaseCache      Phase = "cache"
	PhaseCheckpoint Phase = "checkpoint"
)

// Kind classifies a fault; Hard kinds abort a run, soft kinds can be
// quarantined so the pipeline can keep going inside a hold window.
type Kind string

const (
	KindPath       Kind = "path_escape"
	KindSize       Kind = "size_exceeded"
	KindDuplicate  Kind = "duplicate_digest"
	KindTimebase   Kind = "invalid_timebase"
	KindOverflow   Kind = "overflow"
	KindOrder      Kind = "non_monotonic"
	KindTruncation Kind = "png_truncated"
	KindCRC        Kind = "png_crc"
	KindDigest     Kind = "digest_mismatch"
	KindHold       Kind = "hold_window_exceeded"
	KindMissing    Kind = "missing_frame"
)

// Hard reports whether a fault kind is unrecoverable for the whole run.
func Hard(k Kind) bool {
	switch k {
	case KindPath, KindSize, KindDuplicate, KindTimebase, KindOverflow, KindOrder:
		return true
	default:
		return false
	}
}

// FrameRef locates a single input frame across the relay cluster.
type FrameRef struct {
	Node  string `json:"node"`
	Track string `json:"track"`
	Seq   int64  `json:"seq"`
}

// Error is the unified error model. Every pipeline failure carries the
// node/track/seq triple, the producing phase and a byte offset. Offset is
// -1 when the fault has no byte position, otherwise it points at the
// offending byte (EOF for truncation, CRC field for checksum faults).
type Error struct {
	Ref    FrameRef `json:"ref"`
	Phase  Phase    `json:"phase"`
	Offset int64    `json:"offset"`
	Kind   Kind     `json:"kind"`
	Reason string   `json:"reason"`
}

// NewError builds a clock.Error; offset -1 means "not byte-positioned".
func NewError(ref FrameRef, phase Phase, offset int64, kind Kind, format string, args ...any) *Error {
	return &Error{Ref: ref, Phase: phase, Offset: offset, Kind: kind, Reason: fmt.Sprintf(format, args...)}
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s/%s: node=%s track=%s seq=%d offset=%d: %s",
		e.Phase, e.Kind, e.Ref.Node, e.Ref.Track, e.Ref.Seq, e.Offset, e.Reason)
}

// AsError extracts a *clock.Error from any wrapped error.
func AsError(err error) (*Error, bool) {
	var ce *Error
	if errors.As(err, &ce) {
		return ce, true
	}
	return nil, false
}

// Rate is an integer-rational time base: Num ticks per Den seconds.
type Rate struct {
	Num uint64 `json:"num"`
	Den uint64 `json:"den"`
}

// Valid reports whether the rate is a usable positive rational.
func (r Rate) Valid() bool { return r.Num > 0 && r.Den > 0 }

// MillisPerTick returns the number of milliseconds one tick spans, scaled
// by 1000 to keep integer precision (callers divide when needed).
func Convert(ticks int64, from, to Rate) (int64, error) {
	if !from.Valid() || !to.Valid() {
		return 0, NewError(FrameRef{}, PhaseClock, -1, KindTimebase,
			"invalid rate: from=%d/%d to=%d/%d", from.Num, from.Den, to.Num, to.Den)
	}
	num := new(big.Int).Mul(big.NewInt(ticks), big.NewInt(int64(to.Num)))
	num.Mul(num, big.NewInt(int64(from.Den)))
	den := new(big.Int).Mul(big.NewInt(int64(to.Den)), big.NewInt(int64(from.Num)))
	// Fixed half-up rounding: ties round away from zero.
	half := new(big.Int).Quo(den, big.NewInt(2))
	if num.Sign() >= 0 {
		num.Add(num, half)
	} else {
		num.Sub(num, half)
	}
	out := num.Quo(num, den)
	if !out.IsInt64() {
		return 0, NewError(FrameRef{}, PhaseClock, -1, KindOverflow,
			"conversion of %d ticks overflows int64", ticks)
	}
	return out.Int64(), nil
}

// Millis converts ticks counted in rate r into whole milliseconds.
// The target time base is 1000 ticks per second.
func Millis(ticks int64, r Rate) (int64, error) {
	return Convert(ticks, r, Rate{Num: 1000, Den: 1})
}

// HalfUp divides non-negative integers with the pipeline's fixed
// half-up rule. The boolean is false on overflow of the numerator product.
func HalfUp(a, b int64) (int64, bool) {
	if b <= 0 || a < 0 {
		return 0, false
	}
	num := new(big.Int).Add(big.NewInt(a), big.NewInt(b/2))
	q := num.Quo(num, big.NewInt(b))
	if !q.IsInt64() {
		return 0, false
	}
	return q.Int64(), true
}

// CheckOrder enforces strictly increasing PTS values on one track.
func CheckOrder(prev, cur int64, ref FrameRef) error {
	if cur <= prev {
		return NewError(ref, PhaseClock, -1, KindOrder,
			"pts %d is not greater than previous pts %d", cur, prev)
	}
	return nil
}

// MulOverflow64 returns the 128-bit product of two uint64 values and
// whether the high half is non-zero (i.e. the product overflows uint64).
func MulOverflow64(a, b uint64) (lo, hi uint64, overflow bool) {
	hi, lo = bits.Mul64(a, b)
	return lo, hi, hi != 0
}

// BadCase is the persistent record of one quarantined/rejected frame.
// It extends the unified error with an explicit frame-located flag and
// an optional digest, so bad-case reports survive process restarts.
type BadCase struct {
	Ref      FrameRef `json:"ref"`
	Phase    Phase    `json:"phase"`
	Kind     Kind     `json:"kind"`
	Offset   int64    `json:"offset"`
	Reason   string   `json:"reason"`
	Digest   string   `json:"digest,omitempty"`
	FrameLoc bool     `json:"frame_loc"`
}

// NewBadCase converts a unified Error into a persistent bad-case record.
func NewBadCase(err *Error, digest string, frameLoc bool) *BadCase {
	return &BadCase{
		Ref:      err.Ref,
		Phase:    err.Phase,
		Kind:     err.Kind,
		Offset:   err.Offset,
		Reason:   err.Reason,
		Digest:   digest,
		FrameLoc: frameLoc,
	}
}
