// Package fault defines the shared error model used across parsing,
// composition, rendering, caching and checkpoint recovery.
//
// Every error carries the source identity, the byte tick where the problem
// was observed, the track and processing stage. Callers can recover the
// first offending offset with FirstOffset. Errors are never wrapped with
// fmt.Errorf("%w") in this project; the helpers below preserve the payload.
package fault

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Stage names the processing phase in which an error was detected.
type Stage string

const (
	StageParse      Stage = "parse"
	StageCompose    Stage = "compose"
	StageRender     Stage = "render"
	StageCache      Stage = "cache"
	StageCheckpoint Stage = "checkpoint"
	StageResume     Stage = "resume"
	StageManifest   Stage = "manifest"
)

// Error is the single error type shared by all pairflow subsystems.
type Error struct {
	Code    string `json:"code"`
	Source  string `json:"source,omitempty"`
	Offset  int64  `json:"offset_ticks"`
	Track   string `json:"track,omitempty"`
	Stage   Stage  `json:"stage"`
	Message string `json:"message"`
	Detail  string `json:"detail,omitempty"`
	inner   error
}

// New builds an Error without an underlying cause.
func New(stage Stage, code, source string, offset int64, track, format string, args ...any) *Error {
	return &Error{
		Code:    code,
		Source:  source,
		Offset:  offset,
		Track:   track,
		Stage:   stage,
		Message: fmt.Sprintf(format, args...),
	}
}

// WithDetail returns a copy carrying extra diagnostic context.
func (e *Error) WithDetail(detail string) *Error {
	c := *e
	c.Detail = detail
	return &c
}

// WithTrack returns a copy attributed to another track.
func (e *Error) WithTrack(track string) *Error {
	c := *e
	c.Track = track
	return &c
}

// Unwrap exposes the underlying cause when one was attached.
func (e *Error) Unwrap() error { return e.inner }

// Error renders the error in a single stable line.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(string(e.Stage))
	if e.Source != "" {
		fmt.Fprintf(&b, " %s", e.Source)
	}
	if e.Track != "" {
		fmt.Fprintf(&b, " track=%s", e.Track)
	}
	fmt.Fprintf(&b, " @%d", e.Offset)
	if e.Code != "" {
		fmt.Fprintf(&b, " [%s]", e.Code)
	}
	fmt.Fprintf(&b, ": %s", e.Message)
	if e.Detail != "" {
		fmt.Fprintf(&b, " (%s)", e.Detail)
	}
	return b.String()
}

// MarshalJSON emits a stable object including the classification fields.
func (e *Error) MarshalJSON() ([]byte, error) {
	type alias Error
	return json.Marshal((*alias)(e))
}

// As extracts our error type from an arbitrary chain.
func As(err error) (*Error, bool) {
	for err != nil {
		if fe, ok := err.(*Error); ok {
			return fe, true
		}
		if u, ok := err.(interface{ Unwrap() error }); ok {
			err = u.Unwrap()
			continue
		}
		return nil, false
	}
	return nil, false
}

// Is reports whether err is a pairflow Error with the given code.
func Is(err error, code string) bool {
	fe, ok := As(err)
	return ok && fe.Code == code
}

// FirstOffset scans a chain of errors and returns the smallest observed
// offset together with the stage of the first error in time order. Ties
// resolve to the erlier stage in the slice, then to the lexical stage name.
func FirstOffset(errs []error) (int64, Stage, bool) {
	type item struct {
		off   int64
		stage Stage
		idx   int
	}
	items := make([]item, 0, len(errs))
	for i, err := range errs {
		fe, ok := As(err)
		if !ok || fe == nil {
			continue
		}
		items = append(items, item{off: fe.Offset, stage: fe.Stage, idx: i})
	}
	if len(items) == 0 {
		return 0, "", false
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].off != items[j].off {
			return items[i].off < items[j].off
		}
		return items[i].idx < items[j].idx
	})
	return items[0].off, items[0].stage, true
}
