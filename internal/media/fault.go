// Package media holds the shared frame model, the integer-nanosecond time
// base and the fault type that every archivecheck subsystem reports through.
package media

import (
	"errors"
	"fmt"
	"strings"
)

// FaultCode is a stable, machine-readable failure category.
type FaultCode string

const (
	FaultInvalidManifest    FaultCode = "invalid_manifest"
	FaultUnknownVersion     FaultCode = "unknown_version"
	FaultDuplicateSequence  FaultCode = "duplicate_sequence"
	FaultDuplicateTimestamp FaultCode = "duplicate_timestamp"
	FaultUnsafePath         FaultCode = "unsafe_path"
	FaultTruncatedImage     FaultCode = "truncated_image"
	FaultHashMismatch       FaultCode = "hash_mismatch"
	FaultTimebaseOverflow   FaultCode = "timebase_overflow"
	FaultTimeRegression     FaultCode = "time_regression"
	FaultTimebaseInvalid    FaultCode = "timebase_invalid"
	FaultFrameTooLarge      FaultCode = "frame_too_large"
	FaultDimensionMismatch  FaultCode = "dimension_mismatch"
	FaultUnsupportedImage   FaultCode = "unsupported_image"
	FaultIndexCorrupt       FaultCode = "index_corrupt"
	FaultIndexDuplicate     FaultCode = "index_duplicate"
	FaultIndexOutOfRange    FaultCode = "index_out_of_range"
	FaultBudgetExceeded     FaultCode = "budget_exceeded"
	FaultCanceled           FaultCode = "canceled"
	FaultUnrecoverableIO    FaultCode = "io_unrecoverable"
)

// Pipeline stages. Every fault names the stage that raised it.
const (
	StageMedia    = "media"
	StageAdapter  = "adapter"
	StageTimeline = "timeline"
	StageStream   = "stream"
	StageArchive  = "archive"
)

// TimeSpan is an inclusive nanosecond interval attached to a fault. Set is
// false when the interval is unknown.
type TimeSpan struct {
	StartNs int64 `json:"start_ns"`
	EndNs   int64 `json:"end_ns"`
	Set     bool  `json:"set"`
}

func (s TimeSpan) String() string {
	if !s.Set {
		return "unknown"
	}
	return fmt.Sprintf("[%dns,%dns]", s.StartNs, s.EndNs)
}

// Fault carries enough context that adapter, timeline, stream and archive
// layers can report the same failure without losing source information.
type Fault struct {
	Code        FaultCode `json:"code"`
	Stage       string    `json:"stage"`
	Track       string    `json:"track,omitempty"`
	Frame       int       `json:"frame"`
	HasFrame    bool      `json:"has_frame"`
	Span        TimeSpan  `json:"span"`
	Recoverable bool      `json:"recoverable"`
	Source      string    `json:"source,omitempty"`
	Detail      string    `json:"detail,omitempty"`
	Err         error     `json:"-"`
}

// NewFault builds a fault with a formatted detail message.
func NewFault(code FaultCode, stage, format string, args ...any) *Fault {
	return &Fault{Code: code, Stage: stage, Detail: fmt.Sprintf(format, args...)}
}

func (f *Fault) Error() string {
	var b strings.Builder
	b.WriteString("archivecheck: ")
	b.WriteString(f.Stage)
	b.WriteString("/")
	b.WriteString(string(f.Code))
	if f.Track != "" {
		b.WriteString(" track=")
		b.WriteString(f.Track)
	}
	if f.HasFrame {
		fmt.Fprintf(&b, " frame=%d", f.Frame)
	}
	if f.Span.Set {
		fmt.Fprintf(&b, " time=[%dns,%dns]", f.Span.StartNs, f.Span.EndNs)
	}
	fmt.Fprintf(&b, " recoverable=%t", f.Recoverable)
	if f.Source != "" {
		b.WriteString(" source=")
		b.WriteString(f.Source)
	}
	if f.Detail != "" {
		b.WriteString(": ")
		b.WriteString(f.Detail)
	}
	if f.Err != nil {
		b.WriteString(": ")
		b.WriteString(f.Err.Error())
	}
	return b.String()
}

func (f *Fault) Unwrap() error { return f.Err }

// WithTrack, WithFrame, WithSpan and WithRecoverable attach context and
// return the same fault so calls can be chained at a boundary.
func (f *Fault) WithTrack(track string) *Fault { f.Track = track; return f }

func (f *Fault) WithFrame(frame int) *Fault { f.Frame, f.HasFrame = frame, true; return f }

func (f *Fault) WithSpan(start, end int64) *Fault {
	f.Span = TimeSpan{StartNs: start, EndNs: end, Set: true}
	return f
}

func (f *Fault) WithRecoverable(v bool) *Fault { f.Recoverable = v; return f }

func (f *Fault) WithSource(source string) *Fault { f.Source = source; return f }

func (f *Fault) WithError(err error) *Fault { f.Err = err; return f }

// AsFault extracts a *Fault from an error chain.
func AsFault(err error) (*Fault, bool) {
	var f *Fault
	if errors.As(err, &f) {
		return f, true
	}
	return nil, false
}

// IsRecoverable reports whether an error is a fault explicitly marked
// recoverable. Non-fault errors are treated as unrecoverable.
func IsRecoverable(err error) bool {
	f, ok := AsFault(err)
	return ok && f.Recoverable
}
