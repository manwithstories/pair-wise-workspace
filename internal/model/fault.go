// Package model defines the shared media clock and cross-module fault types
// used by demux, repair, fan-in and remux.
package model

import "fmt"

// Code is a stable, machine-readable fault category shared across modules.
type Code string

const (
	CodeInvalidInput     Code = "INVALID_INPUT"
	CodePathTraversal    Code = "PATH_TRAVERSAL"
	CodeLimitExceeded    Code = "LIMIT_EXCEEDED"
	CodeIllegalRecord    Code = "ILLEGAL_RECORD"
	CodeTruncated        Code = "TRUNCATED_ARCHIVE"
	CodeChecksum         Code = "CHECKSUM_MISMATCH"
	CodeUnrecoverable    Code = "UNRECOVERABLE_GROUP"
	CodeUnknownTrack     Code = "UNKNOWN_TRACK"
	CodeDuplicateID      Code = "DUPLICATE_ID"
	CodeIndexConflict    Code = "INDEX_CONFLICT"
	CodeClock            Code = "CLOCK_VIOLATION"
	CodeBoundary         Code = "BOUNDARY_MISMATCH"
	CodeProxy            Code = "PROXY_FAILED"
	CodeJournalCorrupt   Code = "JOURNAL_CORRUPT"
)

// Fault carries a stable code together with a human message and an optional
// wrapped cause. Fault values match by Code via errors.Is.
type Fault struct {
	Code   Code
	Msg    string
	Fields map[string]any
	Err    error
}

// New builds a root fault.
func New(code Code, msg string) error {
	return Fault{Code: code, Msg: msg}
}

// Wrap wraps an existing error with a code and message.
func Wrap(code Code, msg string, err error) error {
	return Fault{Code: code, Msg: msg, Err: err}
}

// WithField attaches a structured field to a fault for diagnostics.
func WithField(err error, key string, val any) error {
	f, ok := err.(Fault)
	if !ok {
		return err
	}
	if f.Fields == nil {
		f.Fields = map[string]any{}
	}
	f.Fields[key] = val
	return f
}

// WithFields attaches several diagnostic fields as alternating key/value args.
func WithFields(err error, kv ...any) error {
	f, ok := err.(Fault)
	if !ok {
		return err
	}
	if f.Fields == nil {
		f.Fields = map[string]any{}
	}
	for i := 0; i+1 < len(kv); i += 2 {
		if k, ok := kv[i].(string); ok {
			f.Fields[k] = kv[i+1]
		}
	}
	return f
}

func (f Fault) Error() string {
	if f.Err != nil {
		return fmt.Sprintf("%s: %s: %v", f.Code, f.Msg, f.Err)
	}
	return fmt.Sprintf("%s: %s", f.Code, f.Msg)
}

func (f Fault) Unwrap() error { return f.Err }

// Is reports code equality so errors.Is works with bare sentinel Faults.
func (f Fault) Is(target error) bool {
	t, ok := target.(Fault)
	return ok && t.Code != "" && t.Code == f.Code
}

// Sentinel faults reused across modules.
var (
	ErrChecksum      = Fault{Code: CodeChecksum, Msg: "checksum mismatch"}
	ErrUnrecoverable = Fault{Code: CodeUnrecoverable, Msg: "group exceeds XOR recovery capacity"}
	ErrUnknownTrack  = Fault{Code: CodeUnknownTrack, Msg: "unknown track id"}
	ErrDuplicateID   = Fault{Code: CodeDuplicateID, Msg: "duplicate identifier"}
	ErrClock         = Fault{Code: CodeClock, Msg: "media clock violation"}
	ErrBoundary      = Fault{Code: CodeBoundary, Msg: "timeline boundary mismatch"}
	ErrTruncated     = Fault{Code: CodeTruncated, Msg: "archive is truncated"}
)
