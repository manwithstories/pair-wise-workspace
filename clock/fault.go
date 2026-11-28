package clock

import "fmt"

// FaultClass is the unified error classification shared by every
// subsystem. It is deliberately coarse: every error raised inside the
// pipeline is mappable to one of the four archivectl exit codes.
type FaultClass int

const (
	// FaultNone is the zero value and means no fault was recorded.
	FaultNone FaultClass = iota
	// FaultInvalidInput means the archive content itself is malformed
	// (truncation, negative time, wrap-around, misaligned boundaries).
	FaultInvalidInput
	// FaultUnrecoverable means transmission damage exceeded the
	// per-group recovery budget. Already committed segments are retained.
	FaultUnrecoverable
	// FaultIO means a local read or write on an explicitly named path
	// failed. No network paths are ever touched.
	FaultIO
)

// ExitCode maps a fault class onto the archivectl process exit contract:
// 0 success, 2 invalid input, 3 unrecoverable damage, 4 local I/O failure.
func (c FaultClass) ExitCode() int {
	switch c {
	case FaultNone:
		return 0
	case FaultInvalidInput:
		return 2
	case FaultUnrecoverable:
		return 3
	case FaultIO:
		return 4
	default:
		return 2
	}
}

// String renders the class for terminal and manifest output.
func (c FaultClass) String() string {
	switch c {
	case FaultNone:
		return "none"
	case FaultInvalidInput:
		return "invalid_input"
	case FaultUnrecoverable:
		return "unrecoverable"
	case FaultIO:
		return "io"
	default:
		return "unknown"
	}
}

// Fault is the single structured error type produced by the pipeline. It
// records the class, the first offending byte offset (or -1 when the
// fault is not offset-bound), the logical layer and a human message.
type Fault struct {
	Class  FaultClass
	Offset int64
	Layer  string
	Msg    string
}

// NewFault builds a Fault. Pass -1 for offset when no byte position applies.
func NewFault(class FaultClass, offset int64, layer, format string, args ...any) *Fault {
	return &Fault{Class: class, Offset: offset, Layer: layer, Msg: fmt.Sprintf(format, args...)}
}

// Error implements the error interface.
func (f *Fault) Error() string {
	if f.Offset >= 0 {
		return fmt.Sprintf("%s fault in %s at offset %d: %s", f.Class, f.Layer, f.Offset, f.Msg)
	}
	return fmt.Sprintf("%s fault in %s: %s", f.Class, f.Layer, f.Msg)
}

// FirstMissingOffset returns the first byte offset that could not be read,
// or -1 for faults without a positional anchor.
func (f *Fault) FirstMissingOffset() int64 { return f.Offset }

// AsFault extracts a *Fault from any error chain, returning nil if none.
func AsFault(err error) *Fault {
	for err != nil {
		if f, ok := err.(*Fault); ok {
			return f
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return nil
		}
		err = u.Unwrap()
	}
	return nil
}
