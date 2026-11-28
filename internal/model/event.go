// Package model defines the track-agnostic event representation shared by
// every parser, plus the structured error model used for precise fault
// reporting and process exit-code mapping.
package model

import (
	"errors"
	"fmt"
)

// Event kinds. One metadata record on a source track becomes exactly one
// Event on the 90 kHz grid.
const (
	KindSubtitle = "subtitle"
	KindChapter  = "chapter"
	KindID3      = "id3"
	KindEMSG     = "emsg"
	KindSEI      = "sei"
)

// Pipeline stage names. They double as checkpoint keys, so the strings are
// part of the on-disk format and must never be renamed.
const (
	StageParse    = "parse"
	StageAlign    = "align"
	StageManifest = "manifest"
)

// MaxMetadataBytes is the hard cap on a single metadata record (64 MiB).
// Lengths outside [0, MaxMetadataBytes] are rejected before allocation.
const MaxMetadataBytes int64 = 64 * 1024 * 1024

// ByteRange records where a parsed record came from inside its source file.
type ByteRange struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

// Event is a single timed metadata item expressed on the internal 90 kHz
// grid. All timestamps are integer ticks; no float is ever stored here.
type Event struct {
	Kind      string    `json:"kind"`
	Track     string    `json:"track"`
	Source    string    `json:"source"`
	StartTick int64     `json:"start_tick"`
	EndTick   int64     `json:"end_tick"`
	Timescale int64     `json:"src_timescale"`
	Text      string    `json:"text,omitempty"`
	Payload   []byte    `json:"payload,omitempty"`
	Origin    ByteRange `json:"origin"`
}

// DurationTicks returns the event length in ticks (zero for point events).
func (e Event) DurationTicks() int64 { return e.EndTick - e.StartTick }

// Validate enforces cross-parser invariants. Subtitles must carry a
// strictly positive duration on the grid; point events for ID3/emsg/SEI
// are legal and have EndTick == StartTick.
func (e Event) Validate() error {
	if e.EndTick < e.StartTick {
		return &Error{
			Code:     ErrCodeInvalidEvent,
			Material: e.Source,
			Track:    e.Track,
			BadByte:  e.Origin.Offset,
			Message:  "event end precedes start",
		}
	}
	if e.Kind == KindSubtitle && e.EndTick == e.StartTick {
		return &Error{
			Code:     ErrCodeZeroDuration,
			Material: e.Source,
			Track:    e.Track,
			BadByte:  e.Origin.Offset,
			Message:  "subtitle has zero duration",
		}
	}
	return nil
}

// ErrorCode is the stable, machine-readable fault identifier.
type ErrorCode string

const (
	ErrCodeArgument       ErrorCode = "ARGUMENT_INVALID"
	ErrCodeTruncatedFrame ErrorCode = "TRUNCATED_FRAME"
	ErrCodeZeroTimescale  ErrorCode = "ZERO_TIMESCALE"
	ErrCodeInvalidSEI     ErrorCode = "INVALID_SEI_ESCAPE"
	ErrCodeZeroDuration   ErrorCode = "ZERO_DURATION_SUBTITLE"
	ErrCodeOversize       ErrorCode = "METADATA_TOO_LARGE"
	ErrCodeOverflow       ErrorCode = "INTEGER_OVERFLOW"
	ErrCodePathEscape     ErrorCode = "PATH_ESCAPE"
	ErrCodeLengthRange    ErrorCode = "LENGTH_OUT_OF_RANGE"
	ErrCodeBadMagic       ErrorCode = "BAD_MAGIC"
	ErrCodeAlignment      ErrorCode = "ALIGNMENT_SKEW"
	ErrCodeHashMismatch   ErrorCode = "SOURCE_HASH_MISMATCH"
	ErrCodeCheckpoint     ErrorCode = "CHECKPOINT_INVALID"
	ErrCodeCache          ErrorCode = "CACHE_ENTRY_INVALID"
	ErrCodeInvalidEvent   ErrorCode = "INVALID_EVENT"
	ErrCodeInterrupted    ErrorCode = "INTERRUPTED_AT_CHECKPOINT"
)

// Error is the structured fault type. ExpectedByte/BadByte carry the first
// erroneous source byte (-1 when the fault has no byte position).
type Error struct {
	Code         ErrorCode `json:"code"`
	Material     string    `json:"material,omitempty"`
	Track        string    `json:"track,omitempty"`
	ExpectedByte int64     `json:"expected_byte"`
	BadByte      int64     `json:"bad_byte"`
	Message      string    `json:"message"`
	Err          error     `json:"-"`
}

func (e *Error) Error() string {
	loc := e.Material
	if e.Track != "" {
		loc += "/" + e.Track
	}
	if e.BadByte >= 0 {
		loc += fmt.Sprintf("@byte=%d", e.BadByte)
	}
	s := fmt.Sprintf("%s: %s", e.Code, loc)
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.Err }

// NewError builds a structured error with no byte position.
func NewError(code ErrorCode, material, track, msg string) *Error {
	return &Error{Code: code, Material: material, Track: track, ExpectedByte: -1, BadByte: -1, Message: msg}
}

// ByteError builds a structured error positioned at the first bad byte.
func ByteError(code ErrorCode, material, track string, expected, bad int64, msg string) *Error {
	return &Error{Code: code, Material: material, Track: track, ExpectedByte: expected, BadByte: bad, Message: msg}
}

// ExitCode maps an error code to the documented process exit code.
func (e *Error) ExitCode() int {
	switch e.Code {
	case ErrCodeArgument, ErrCodePathEscape:
		return 2
	case ErrCodeTruncatedFrame, ErrCodeZeroTimescale, ErrCodeInvalidSEI,
		ErrCodeZeroDuration, ErrCodeOversize, ErrCodeOverflow,
		ErrCodeLengthRange, ErrCodeBadMagic, ErrCodeInvalidEvent:
		return 3
	case ErrCodeHashMismatch, ErrCodeCheckpoint, ErrCodeCache, ErrCodeAlignment:
		return 4
	case ErrCodeInterrupted:
		return 75
	default:
		return 1
	}
}

// AsError extracts a *model.Error from any wrapped error.
func AsError(err error) (*Error, bool) {
	var me *Error
	if errors.As(err, &me) {
		return me, true
	}
	return nil, false
}

// ValidateRecordLength rejects lengths that are negative, exceed the 64 MiB
// per-record cap, or run past the remaining source bytes. It never
// allocates; callers invoke it before slicing.
func ValidateRecordLength(material, track string, length, remaining, offset int64) error {
	if length < 0 {
		return ByteError(ErrCodeLengthRange, material, track, -1, offset, "negative record length")
	}
	if length > MaxMetadataBytes {
		return ByteError(ErrCodeOversize, material, track, -1, offset,
			fmt.Sprintf("record %d bytes exceeds 64 MiB cap", length))
	}
	if length > remaining {
		return ByteError(ErrCodeTruncatedFrame, material, track,
			offset+length, offset+remaining, "record extends past end of source")
	}
	return nil
}
