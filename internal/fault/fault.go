// Package fault defines the typed error model shared by every archive
// pipeline stage.  Each error carries the stage that detected the problem, the
// copy it came from and, where meaningful, the raw byte offset inside that
// copy.  Exit codes are derived only from the error kind, never from string
// matching, so the terminal contract stays stable.
package fault

import (
	"errors"
	"fmt"
	"strings"
)

// Kind classifies an archive pipeline failure.
type Kind int

const (
	// KindUnknown is an unclassified failure (exit code 1).
	KindUnknown Kind = iota
	// KindFormat is a malformed WAV, manifest or request (exit code 2).
	KindFormat
	// KindConflict is an unresolved recovery or metadata conflict (exit code 3).
	KindConflict
	// KindVerify is a deliverable that does not re-verify (exit code 4).
	KindVerify
	// KindInterrupt is a deliberately simulated interruption (exit code 75).
	KindInterrupt
)

// String returns the stable, lower-case name used in terminal output.
func (k Kind) String() string {
	switch k {
	case KindFormat:
		return "format"
	case KindConflict:
		return "conflict"
	case KindVerify:
		return "verify"
	case KindInterrupt:
		return "interrupt"
	default:
		return "error"
	}
}

// Error is the pipeline-wide typed error.
type Error struct {
	Kind    Kind
	Stage   string // pipeline stage, e.g. "riff", "recover", "normalize"
	Copy    string // copy identifier when the failure is copy-local
	Message string
	Offset  int64 // raw byte offset inside Copy, valid only when HasOffset
	HasOff  bool
	// Code is an optional stable machine-readable reason (for example
	// "truncated" versus "structure") so callers classify without matching
	// human-readable text.
	Code string
}

// Error implements error.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(e.Kind.String())
	b.WriteByte(':')
	if e.Stage != "" {
		fmt.Fprintf(&b, " stage=%s", e.Stage)
	}
	if e.Copy != "" {
		fmt.Fprintf(&b, " copy=%s", e.Copy)
	}
	b.WriteString(": ")
	b.WriteString(e.Message)
	if e.HasOff {
		fmt.Fprintf(&b, " [byte_offset=%d]", e.Offset)
	}
	return b.String()
}

// New builds an error without a byte offset.
func New(kind Kind, stage, message string) error {
	return &Error{Kind: kind, Stage: stage, Message: message}
}

// Formatf builds a format error.
func Formatf(stage, format string, args ...any) error {
	return &Error{Kind: KindFormat, Stage: stage, Message: fmt.Sprintf(format, args...)}
}

// FormatAt builds a format error tied to a raw byte offset.
func FormatAt(stage string, offset int64, format string, args ...any) error {
	return &Error{
		Kind:    KindFormat,
		Stage:   stage,
		Message: fmt.Sprintf(format, args...),
		Offset:  offset,
		HasOff:  true,
	}
}

// CodeAt builds a format error with a stable reason code and byte offset.
func CodeAt(stage, code string, offset int64, format string, args ...any) error {
	return &Error{
		Kind:    KindFormat,
		Stage:   stage,
		Message: fmt.Sprintf(format, args...),
		Offset:  offset,
		HasOff:  true,
		Code:    code,
	}
}

// CodeOf returns the stable reason code carried by err, or "".
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// CopyAt builds an error tied to a named copy and a byte offset inside it.
func CopyAt(kind Kind, stage, copy string, offset int64, format string, args ...any) error {
	return &Error{
		Kind:    kind,
		Stage:   stage,
		Copy:    copy,
		Message: fmt.Sprintf(format, args...),
		Offset:  offset,
		HasOff:  true,
	}
}

// Interrupt marks a run intentionally stopped before commit.
func Interrupt(stage, format string, args ...any) error {
	return &Error{Kind: KindInterrupt, Stage: stage, Message: fmt.Sprintf(format, args...)}
}

// KindOf reports the kind carried by err.  Non-pipeline errors map to
// KindUnknown and nil maps to KindUnknown as well.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return KindUnknown
}

// ExitCode maps an error onto the documented terminal exit codes.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	switch KindOf(err) {
	case KindFormat:
		return 2
	case KindConflict:
		return 3
	case KindVerify:
		return 4
	case KindInterrupt:
		return 75
	default:
		return 1
	}
}
