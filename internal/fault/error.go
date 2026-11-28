// Package fault defines the unified error model shared by every subsystem.
// Errors carry the failing DAG node, the media track and the packet sequence
// number so that operations staff can locate a defect without re-running.
package fault

import (
	"errors"
	"fmt"
)

// Kind classifies a failure for exit-code and reporting purposes.
type Kind int

const (
	KindUnknown Kind = iota
	KindUnknownCodec
	KindTruncated
	KindDuplicate
	KindReorder
	KindLate
	KindLoss
	KindWrap
	KindSSRCConflict
	KindNonMonotonicPTS
	KindChannelMissing
	KindClipping
	KindBlocked
	KindUnrecoverable
	KindIO
	KindCorrupt
	KindManifestMismatch
)

var kindNames = map[Kind]string{
	KindUnknown:          "unknown",
	KindUnknownCodec:     "unknown_codec",
	KindTruncated:        "truncated",
	KindDuplicate:        "duplicate",
	KindReorder:          "reorder",
	KindLate:             "late",
	KindLoss:             "loss",
	KindWrap:             "wrap",
	KindSSRCConflict:     "ssrc_conflict",
	KindNonMonotonicPTS:  "non_monotonic_pts",
	KindChannelMissing:   "channel_missing",
	KindClipping:         "clipping",
	KindBlocked:          "blocked",
	KindUnrecoverable:    "unrecoverable",
	KindIO:               "io",
	KindCorrupt:          "corrupt",
	KindManifestMismatch: "manifest_mismatch",
}

func (k Kind) String() string {
	if s, ok := kindNames[k]; ok {
		return s
	}
	return "unknown"
}

// Error is the pipeline-wide error type.
type Error struct {
	Kind  Kind
	Node  string // DAG node that raised the error, "" if outside the DAG
	Track int    // media track index, -1 when not applicable
	Seq   int64  // packet sequence number, -1 when not applicable
	Msg   string
	Err   error // wrapped cause, may be nil
}

// New builds an Error. Pass -1 for Track or Seq when not applicable.
func New(kind Kind, node string, track int, seq int64, msg string) *Error {
	return &Error{Kind: kind, Node: node, Track: track, Seq: seq, Msg: msg}
}

// Wrap builds an Error wrapping a lower-level cause.
func Wrap(kind Kind, node string, err error, msg string) *Error {
	return &Error{Kind: kind, Node: node, Track: -1, Seq: -1, Msg: msg, Err: err}
}

func (e *Error) Error() string {
	s := fmt.Sprintf("kind=%s", e.Kind)
	if e.Node != "" {
		s += fmt.Sprintf(" node=%s", e.Node)
	}
	if e.Track >= 0 {
		s += fmt.Sprintf(" track=%d", e.Track)
	}
	if e.Seq >= 0 {
		s += fmt.Sprintf(" seq=%d", e.Seq)
	}
	if e.Msg != "" {
		s += " " + e.Msg
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.Err }

// Is reports whether err (or anything it wraps) is a fault of kind k.
func Is(err error, k Kind) bool {
	var fe *Error
	if errors.As(err, &fe) {
		return fe.Kind == k
	}
	return false
}

// KindOf returns the fault kind of err, or KindUnknown.
func KindOf(err error) Kind {
	var fe *Error
	if errors.As(err, &fe) {
		return fe.Kind
	}
	return KindUnknown
}
