package model

import (
	"errors"
	"fmt"
	"strings"
)

// Stage names the subsystem that produced an error. Every module reports the
// same vocabulary so a terminal consumer can trace a bad event end to end.
type Stage string

const (
	StageManifest   Stage = "manifest"
	StageInput      Stage = "input"
	StageParse      Stage = "parse"
	StageCalibrate  Stage = "calibrate"
	StageIndex      Stage = "index"
	StageCheckpoint Stage = "checkpoint"
	StagePublish    Stage = "publish"
	StageVerify     Stage = "verify"
)

// Code is a stable machine-readable failure reason.
type Code string

const (
	CodeInvalidManifest   Code = "invalid_manifest"
	CodeInputIO           Code = "input_io"
	CodeTruncatedHeader   Code = "truncated_header"
	CodeInvalidLength     Code = "invalid_length"
	CodeOffsetOutOfBounds Code = "offset_out_of_bounds"
	CodeRecordTooLarge    Code = "record_too_large"
	CodeMalformedRecord   Code = "malformed_record"
	CodeOutOfOrder        Code = "out_of_order"
	CodeAnchorOrder       Code = "anchor_order"
	CodeAnchorRange       Code = "anchor_range"
	CodeCorrectionTooBig  Code = "correction_too_large"
	CodeNumericOverflow   Code = "numeric_overflow"
	CodeWorkExists        Code = "work_exists"
	CodeNoCheckpoint      Code = "no_checkpoint"
	CodeCheckpointDigest  Code = "checkpoint_digest_mismatch"
	CodeDuplicateEvent    Code = "duplicate_event"
	CodeTrackRejected     Code = "track_rejected"
	CodeInvalidIndex      Code = "invalid_index"
	CodeQueryMismatch     Code = "query_mismatch"
)

// MediaError is the single error shape shared by all modules. TrackID is the
// manifest track, Stage the failing subsystem, Offset the absolute byte
// position in the source when known, and Time the affected program time when
// known. Msg carries human context; Err preserves the wrapped cause.
type MediaError struct {
	TrackID   int
	Stage     Stage
	Code      Code
	Offset    int64
	HasOffset bool
	Time      MediaTime
	HasTime   bool
	Msg       string
	Err       error
}

func (e *MediaError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "stage=%s code=%s track_id=%d", e.Stage, e.Code, e.TrackID)
	if e.HasOffset {
		fmt.Fprintf(&b, " source_offset=%d", e.Offset)
	}
	if e.HasTime {
		fmt.Fprintf(&b, " time_ns=%d", e.Time.Ns)
	}
	if e.Msg != "" {
		b.WriteString(" msg=")
		b.WriteString(strconv_Quote(e.Msg))
	}
	if e.Err != nil {
		b.WriteString(" cause=")
		b.WriteString(strconv_Quote(e.Err.Error()))
	}
	return b.String()
}

// strconv_Quote avoids importing strconv just for error rendering.
func strconv_Quote(s string) string {
	const hex = "0123456789abcdef"
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c >= 0x20 && c < 0x7f:
			b.WriteByte(c)
		default:
			b.WriteString("\\x")
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xf])
		}
	}
	b.WriteByte('"')
	return b.String()
}

func (e *MediaError) Unwrap() error { return e.Err }

// WithOffset attaches an absolute source byte offset.
func (e *MediaError) WithOffset(off int64) *MediaError {
	e.Offset, e.HasOffset = off, true
	return e
}

// WithTime attaches the affected program time.
func (e *MediaError) WithTime(t MediaTime) *MediaError {
	e.Time, e.HasTime = t, true
	return e
}

// NewError builds a MediaError.
func NewError(trackID int, stage Stage, code Code, msg string) *MediaError {
	return &MediaError{TrackID: trackID, Stage: stage, Code: code, Msg: msg}
}

// WrapError builds a MediaError that wraps cause.
func WrapError(trackID int, stage Stage, code Code, msg string, cause error) *MediaError {
	return &MediaError{TrackID: trackID, Stage: stage, Code: code, Msg: msg, Err: cause}
}

// AsMediaError returns err as *MediaError when it wraps one.
func AsMediaError(err error) (*MediaError, bool) {
	var me *MediaError
	if errors.As(err, &me) {
		return me, true
	}
	return nil, false
}
