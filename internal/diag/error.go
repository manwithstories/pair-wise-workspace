// Package diag defines the diagnostic error model shared by the ingest, index
// and alignment subsystems. Every recoverable or fatal finding carries the
// originating track, the first offending byte offset, the affected half-open
// time range and whether scanning may continue past it.
package diag

import (
	"errors"
	"fmt"

	"archivist/internal/clock"
)

// ErrInvalid is the sentinel for malformed parameters or geometry.
var ErrInvalid = errors.New("diag: invalid argument")

// UnknownOffset marks a diagnostic that is not tied to a byte position.
const UnknownOffset int64 = -1

// Kind classifies a diagnostic without parsing the message text.
type Kind string

const (
	KindTruncated     Kind = "truncated"
	KindInvalidLength Kind = "invalid_length"
	KindCorrupt       Kind = "corrupt_payload"
	KindOverflow      Kind = "overflow"
	KindRegression    Kind = "regression"
	KindOutOfRange    Kind = "out_of_range"
	KindInvalid       Kind = "invalid"
	KindExpiredIndex  Kind = "expired_index"
	KindDigest        Kind = "digest_mismatch"
	KindIO            Kind = "io"
	KindParam         Kind = "parameter"
)

// Error is a diagnostic with archival provenance. It implements error and
// errors.Unwrap.
type Error struct {
	Op          string      // operation, e.g. "vtt.cue" or "align"
	Kind        Kind        // machine-readable class
	Track       string      // logical track id, empty when not track-specific
	File        string      // source path relative to the input root, when known
	Offset      int64       // first bad byte offset, or UnknownOffset
	Range       clock.Range // affected half-open time range
	HasRange    bool        // whether Range is meaningful
	Recoverable bool        // true if the scanner may skip and continue
	Err         error       // underlying cause, optional
}

// Error renders a stable, greppable one-line diagnostic.
func (e *Error) Error() string {
	msg := fmt.Sprintf("%s: %s", e.Op, e.Kind)
	if e.Track != "" {
		msg += " track=" + e.Track
	}
	if e.File != "" {
		msg += " file=" + e.File
	}
	if e.Offset != UnknownOffset {
		msg += fmt.Sprintf(" offset=%d", e.Offset)
	}
	if e.HasRange {
		msg += fmt.Sprintf(" range=[%d,%d)", int64(e.Range.Start), int64(e.Range.End))
	}
	if e.Recoverable {
		msg += " recoverable=true"
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap exposes the underlying cause.
func (e *Error) Unwrap() error { return e.Err }

// New builds a diagnostic. Use UnknownOffset when no byte position applies.
func New(op string, kind Kind, track string, offset int64, rng clock.Range, hasRange, recoverable bool, cause error) *Error {
	return &Error{
		Op:          op,
		Kind:        kind,
		Track:       track,
		Offset:      offset,
		Range:       rng,
		HasRange:    hasRange,
		Recoverable: recoverable,
		Err:         cause,
	}
}

// Wrap converts cause into a diagnostic, preserving an existing one. Fields
// already set by a lower layer win; zero-valued fields are filled in.
func Wrap(cause error, op string, kind Kind, track string, offset int64) error {
	if cause == nil {
		return nil
	}
	var existing *Error
	if errors.As(cause, &existing) {
		return cause
	}
	return New(op, kind, track, offset, clock.Range{}, false, false, cause)
}

// As returns the diagnostic embedded in err, if any.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// IsRecoverable reports whether err is a recoverable diagnostic.
func IsRecoverable(err error) bool {
	e, ok := As(err)
	return ok && e.Recoverable
}

// IsKind reports whether err is a diagnostic of the given kind.
func IsKind(err error, kind Kind) bool {
	e, ok := As(err)
	return ok && e.Kind == kind
}

// Collector accumulates recoverable diagnostics while a scan continues and
// remembers the first fatal one.
type Collector struct {
	Items []*Error
	Fatal error
}

// Add records a diagnostic. Recoverable ones are appended; the first fatal
// error is retained.
func (c *Collector) Add(err error) {
	if err == nil {
		return
	}
	e, ok := As(err)
	if !ok {
		if c.Fatal == nil {
			c.Fatal = err
		}
		return
	}
	if e.Recoverable {
		c.Items = append(c.Items, e)
		return
	}
	if c.Fatal == nil {
		c.Fatal = err
	}
}

// Count returns the number of recoverable findings.
func (c *Collector) Count() int { return len(c.Items) }

// FirstOffset returns the smallest known byte offset among findings, which is
// the first bad input position seen by the scan.
func (c *Collector) FirstOffset() (int64, bool) {
	best := UnknownOffset
	found := false
	for _, e := range c.Items {
		if e.Offset == UnknownOffset {
			continue
		}
		if !found || e.Offset < best {
			best, found = e.Offset, true
		}
	}
	return best, found
}
