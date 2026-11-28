// Package media implements deterministic gathering, normalization,
// segmentation and analysis of local MXF/MP4 multi-track material.
//
// All errors produced by the package carry structured provenance (source
// file, track index, byte offset and affected time range) so that corruption
// can be located within one byte and the origin of a conflict is preserved
// across the normalization and analysis stages.
package media

import (
	"errors"
	"fmt"
)

// Stage identifies the pipeline stage in which an error occurred.
type Stage string

const (
	StageDemux      Stage = "demux"
	StageNormalize  Stage = "normalize"
	StageSegment    Stage = "segment"
	StageSilence    Stage = "silence"
	StageFingerprint Stage = "fingerprint"
	StageStream     Stage = "stream"
	StageCache      Stage = "cache"
	StageCheckpoint Stage = "checkpoint"
)

// Kind classifies errors independently from their textual message so that
// callers can branch on machine-readable categories.
type Kind string

const (
	KindCorrupt      Kind = "corrupt_input"
	KindInvalidCrop  Kind = "invalid_crop"
	KindTimestamp    Kind = "timestamp_overflow"
	KindSourceMismatch Kind = "source_mismatch"
	KindMemoryLimit  Kind = "memory_limit_exceeded"
	KindCanceled     Kind = "canceled"
	KindUnrecoverable Kind = "unrecoverable"
	KindArgument     Kind = "argument"
)

// TimeRange is a half-open interval [StartUs, EndUs) expressed in the
// pipeline-wide microsecond time base. A zero value means "not applicable".
type TimeRange struct {
	StartUs int64 `json:"start_us"`
	EndUs   int64 `json:"end_us"`
}

// Empty reports whether the range carries no time information.
func (t TimeRange) Empty() bool { return t.StartUs == 0 && t.EndUs == 0 }

// Error is the single structured error model shared by every stage.
// It is safe to compare wrapped errors with errors.As and to serialize the
// value directly into checkpoints and reports.
type Error struct {
	Stage    Stage     `json:"stage"`
	Kind     Kind      `json:"kind"`
	Source   string    `json:"source,omitempty"`
	Track    int       `json:"track,omitempty"`
	ByteOff  int64     `json:"byte_offset,omitempty"`
	Range    TimeRange `json:"range"`
	Message  string    `json:"message"`
	Cause    error     `json:"-"`
}

// Error implements error.
func (e *Error) Error() string {
	s := fmt.Sprintf("%s/%s", e.Stage, e.Kind)
	if e.Source != "" {
		s += " source=" + e.Source
	}
	if e.Track >= 0 {
		s += fmt.Sprintf(" track=%d", e.Track)
	}
	if e.ByteOff >= 0 {
		s += fmt.Sprintf(" offset=%d", e.ByteOff)
	}
	if !e.Range.Empty() {
		s += fmt.Sprintf(" range=[%d,%d)us", e.Range.StartUs, e.Range.EndUs)
	}
	s += ": " + e.Message
	if e.Cause != nil {
		s += ": " + e.Cause.Error()
	}
	return s
}

// Unwrap exposes the wrapped cause for errors.Is/errors.As.
func (e *Error) Unwrap() error { return e.Cause }

// WithRange returns a copy of the error carrying the given time range.
func (e *Error) WithRange(r TimeRange) *Error {
	cp := *e
	cp.Range = r
	return &cp
}

// WithOffset returns a copy of the error carrying the given byte offset.
func (e *Error) WithOffset(off int64) *Error {
	cp := *e
	cp.ByteOff = off
	return &cp
}

// NewError builds a structured error. Track and byte offset default to -1
// (unknown) unless explicitly set through the builder methods.
func NewError(st Stage, k Kind, msg string) *Error {
	return &Error{Stage: st, Kind: k, Message: msg, Track: -1, ByteOff: -1}
}

// WrapError annotates a cause with structured provenance. When the cause is
// itself a *Error, its source/track/offset/range is inherited unless the
// caller has already supplied a value, so provenance survives stage
// transitions instead of being overwritten by the outer wrapper.
func WrapError(st Stage, k Kind, msg string, cause error) *Error {
	e := &Error{Stage: st, Kind: k, Message: msg, Cause: cause, Track: -1, ByteOff: -1}
	var inner *Error
	if errors.As(cause, &inner) {
		e.Source = inner.Source
		e.Track = inner.Track
		e.ByteOff = inner.ByteOff
		e.Range = inner.Range
	}
	return e
}

// AsError extracts a *Error from any wrapped error chain.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// Sentinel errors for cheap identity checks.
var (
	ErrCanceled       = errors.New("pipeline canceled")
	ErrMemoryLimit    = errors.New("bounded queue memory limit exceeded")
	ErrUnrecoverable  = errors.New("unrecoverable corruption")
	ErrSourceMismatch = errors.New("source digest or normalization mismatch")
)
