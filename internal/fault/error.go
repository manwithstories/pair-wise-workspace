// Package fault defines the shared error model used by every relay
// subsystem. Errors carry a stable machine-readable code, a byte or sample
// offset when one is known, and an exit class so the command line adapter can
// map failures onto documented process exit codes.
package fault

import (
	"errors"
	"fmt"
)

// Class groups failures by the process exit code they produce.
type Class int

const (
	// ClassInternal is an unexpected local failure (exit code 1).
	ClassInternal Class = iota
	// ClassUsage is a bad argument or an unsupported input format (exit 2).
	ClassUsage
	// ClassInvariant is a boundary, hash, clock or recovery violation (exit 3).
	ClassInvariant
)

// ExitCode returns the documented process exit code for the class.
func (c Class) ExitCode() int {
	switch c {
	case ClassUsage:
		return 2
	case ClassInvariant:
		return 3
	default:
		return 1
	}
}

// Code is a stable error identifier. It is safe to pattern match on it and it
// is printed verbatim by the verification report.
type Code string

const (
	CodeInvalidArgument Code = "invalid_argument"
	CodeUnsafePath      Code = "unsafe_path"
	CodeUnsupported     Code = "unsupported_format"

	CodeRIFFHeader   Code = "riff_header"
	CodeRIFFLength   Code = "riff_length"
	CodeOddChunk     Code = "odd_chunk"
	CodeTruncated    Code = "truncated"
	CodePartialFrame Code = "partial_frame"
	CodeBlockAlign   Code = "block_align"
	CodeChannels     Code = "channels"
	CodeBitDepth     Code = "bit_depth"
	CodeSampleRate   Code = "sample_rate"

	CodeClockRegression Code = "clock_regression"
	CodeOutOfWindow     Code = "out_of_window"
	CodeUnrecoverable   Code = "unrecoverable"
	CodeBackpressure    Code = "backpressure"

	CodeBoundaryMismatch Code = "boundary_mismatch"
	CodeHashMismatch     Code = "hash_mismatch"
	CodeRecoveryFailed   Code = "recovery_failed"
	CodeLoudness         Code = "loudness"
	CodeManifest         Code = "manifest"
)

// Error is the concrete error shared by all subsystems.
type Error struct {
	Code   Code
	Class  Class
	Op     string
	Path   string
	Offset int64 // byte offset in the input, when meaningful
	Frame  int64 // frame or sample position, when meaningful
	Detail string
	Err    error
}

// Error renders a single line that keeps the location fields greppable.
func (e *Error) Error() string {
	msg := string(e.Code)
	if e.Op != "" {
		msg += " " + e.Op
	}
	if e.Path != "" {
		msg += " " + e.Path
	}
	if e.Offset > 0 {
		msg += fmt.Sprintf(" off=%d", e.Offset)
	}
	if e.Frame > 0 {
		msg += fmt.Sprintf(" frame=%d", e.Frame)
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap exposes the wrapped cause.
func (e *Error) Unwrap() error { return e.Err }

// Is matches on the stable code so callers can use errors.Is with a probe.
func (e *Error) Is(target error) bool {
	var t *Error
	if errors.As(target, &t) {
		return t.Code == e.Code
	}
	return false
}

// New builds an error with the given code and class.
func New(class Class, code Code, op string, detail string) *Error {
	return &Error{Code: code, Class: class, Op: op, Detail: detail}
}

// At is a shorthand for a located error.
func At(class Class, code Code, op, path string, offset int64, detail string) *Error {
	return &Error{Code: code, Class: class, Op: op, Path: path, Offset: offset, Detail: detail}
}

// Wrap attaches a cause.
func (e *Error) Wrap(err error) *Error {
	e.Err = err
	return e
}

// WithFrame records a sample or frame position.
func (e *Error) WithFrame(frame int64) *Error {
	e.Frame = frame
	return e
}

// WithPath records the input path.
func (e *Error) WithPath(path string) *Error {
	e.Path = path
	return e
}

// ExitCode reports the process exit code for any error. Non fault errors are
// internal failures.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var fe *Error
	if errors.As(err, &fe) {
		return fe.Class.ExitCode()
	}
	return ClassInternal.ExitCode()
}

// Classify returns the class of any error.
func Classify(err error) Class {
	var fe *Error
	if errors.As(err, &fe) {
		return fe.Class
	}
	return ClassInternal
}

// CodeOf returns the stable code of any error, or "internal" for plain errors.
func CodeOf(err error) string {
	var fe *Error
	if errors.As(err, &fe) {
		return string(fe.Code)
	}
	if err == nil {
		return ""
	}
	return "internal"
}
