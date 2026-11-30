// Package model defines the shared fault taxonomy and exit codes used by every
// archivectl stage. Faults are classified so that the manifest can record
// recoverable damage while a fatal error stops the run at the latest checkpoint.
package model

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"syscall"
)

// Severity tells the pipeline whether processing may continue.
type Severity string

const (
	SeverityRecoverable   Severity = "recoverable"
	SeverityUnrecoverable Severity = "unrecoverable"
)

// FaultClass is a stable, machine readable damage category.
type FaultClass string

const (
	ClassCorruptHeader      FaultClass = "corrupt_header"
	ClassIllegalLength      FaultClass = "illegal_length"
	ClassMissingRTCP        FaultClass = "missing_rtcp"
	ClassTruncatedTail      FaultClass = "truncated_tail"
	ClassDroppedPacket      FaultClass = "dropped_packet"
	ClassLatePacket         FaultClass = "late_packet"
	ClassDuplicatePacket    FaultClass = "duplicate_packet"
	ClassDuplicateRetry     FaultClass = "duplicate_retry"
	ClassDiskFull           FaultClass = "disk_full"
	ClassConfigMissing      FaultClass = "config_missing"
	ClassDecodeError        FaultClass = "decode_error"
	ClassEncodeError        FaultClass = "encode_error"
	ClassIOError            FaultClass = "io_error"
	ClassSegmentBoundary    FaultClass = "segment_boundary"
	ClassCheckpointMismatch FaultClass = "checkpoint_mismatch"
)

// DefaultSeverity reports whether a class normally permits continued processing.
func (c FaultClass) DefaultSeverity() Severity {
	switch c {
	case ClassIllegalLength, ClassDiskFull, ClassConfigMissing, ClassCheckpointMismatch:
		return SeverityUnrecoverable
	default:
		return SeverityRecoverable
	}
}

// Fault is a single classified event. RecvSeq points at the original receive
// sequence of the offending record when one exists; it is never rewritten.
type Fault struct {
	Class    FaultClass `json:"class"`
	Severity Severity   `json:"severity"`
	RecvSeq  *uint64    `json:"recv_seq,omitempty"`
	RTPSeq   *uint16    `json:"rtp_seq,omitempty"`
	Stream   string     `json:"stream,omitempty"`
	Detail   string     `json:"detail,omitempty"`
}

func (f Fault) Error() string {
	s := string(f.Class)
	if f.RecvSeq != nil {
		s += fmt.Sprintf(" recv=%d", *f.RecvSeq)
	}
	if f.Detail != "" {
		s += ": " + f.Detail
	}
	return s
}

// NewFault builds a fault with the class default severity.
func NewFault(class FaultClass, recvSeq *uint64, detail string) Fault {
	return Fault{Class: class, Severity: class.DefaultSeverity(), RecvSeq: recvSeq, Detail: detail}
}

// FaultLog keeps bounded, deterministic samples per class plus exact counts.
type FaultLog struct {
	mu      sync.Mutex
	counts  map[FaultClass]int
	samples map[FaultClass][]Fault
	order   []FaultClass
}

const maxSamplesPerClass = 32

func NewFaultLog() *FaultLog {
	return &FaultLog{counts: map[FaultClass]int{}, samples: map[FaultClass][]Fault{}}
}

func (l *FaultLog) Add(f Fault) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.counts == nil {
		l.counts = map[FaultClass]int{}
		l.samples = map[FaultClass][]Fault{}
	}
	if _, ok := l.counts[f.Class]; !ok {
		l.order = append(l.order, f.Class)
	}
	l.counts[f.Class]++
	if len(l.samples[f.Class]) < maxSamplesPerClass {
		l.samples[f.Class] = append(l.samples[f.Class], f)
	}
}

// Count returns the number of recorded faults of a class.
func (l *FaultLog) Count(c FaultClass) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.counts[c]
}

// Total returns the number of faults across all classes.
func (l *FaultLog) Total() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := 0
	for _, n := range l.counts {
		t += n
	}
	return t
}

// Snapshot is a JSON friendly view with classes sorted by name.
type Snapshot struct {
	Counts  map[string]int     `json:"counts"`
	Samples map[string][]Fault `json:"samples"`
}

func (l *FaultLog) Snapshot() Snapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := Snapshot{Counts: map[string]int{}, Samples: map[string][]Fault{}}
	classes := make([]string, 0, len(l.counts))
	for c := range l.counts {
		classes = append(classes, string(c))
	}
	sort.Strings(classes)
	for _, c := range classes {
		out.Counts[c] = l.counts[FaultClass(c)]
		if s := l.samples[FaultClass(c)]; len(s) > 0 {
			out.Samples[c] = append([]Fault(nil), s...)
		}
	}
	return out
}

// UnrecoverableError wraps an error that must stop the run.
type UnrecoverableError struct {
	Fault Fault
	Err   error
}

func (e *UnrecoverableError) Error() string {
	if e.Err == nil {
		return e.Fault.Error()
	}
	return e.Fault.Error() + ": " + e.Err.Error()
}

func (e *UnrecoverableError) Unwrap() error { return e.Err }

func IsUnrecoverable(err error) bool {
	var ue *UnrecoverableError
	if errors.As(err, &ue) {
		return true
	}
	// A bare Fault that was classified unrecoverable (for example disk full)
	// also stops the run, so callers can pass it back up unchanged.
	var f Fault
	if errors.As(err, &f) {
		return f.Severity == SeverityUnrecoverable
	}
	return false
}

// ClassifyIO maps local filesystem failures onto the fault taxonomy.
func ClassifyIO(err error, recvSeq *uint64, detail string) Fault {
	class := ClassIOError
	switch {
	case errors.Is(err, syscall.ENOSPC):
		class = ClassDiskFull
	case errors.Is(err, os.ErrPermission):
		class = ClassIOError
	}
	return NewFault(class, recvSeq, detail)
}

// Exit codes fixed by the archivectl contract.
const (
	ExitOK            = 0
	ExitInternal      = 1
	ExitUnrecoverable = 2
	ExitPaused        = 75
)

// ErrPaused is returned when processing stopped intentionally at a checkpoint.
var ErrPaused = errors.New("paused at checkpoint")

// ExitCode maps a runner error to the documented process exit code.
func ExitCode(err error) int {
	switch {
	case err == nil:
		return ExitOK
	case errors.Is(err, ErrPaused):
		return ExitPaused
	case IsUnrecoverable(err):
		return ExitUnrecoverable
	default:
		return ExitInternal
	}
}
