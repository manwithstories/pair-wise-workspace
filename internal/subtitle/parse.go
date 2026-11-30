// Package subtitle parses SRT and WebVTT subtitle files into a validated,
// line-addressable cue list. Cue boundaries are kept as exact durations so the
// remux stage can align them to a time base rather than to frame indices.
package subtitle

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/asticode/go-astisub"

	"mediad/internal/clock"
)

// Format identifies a subtitle container.
type Format int

const (
	FormatSRT Format = iota
	FormatWebVTT
)

// String names the format.
func (f Format) String() string {
	if f == FormatWebVTT {
		return "webvtt"
	}
	return "srt"
}

// Cue is one validated subtitle entry.
type Cue struct {
	Index int
	Start time.Duration
	End   time.Duration
	Text  string
	// Line is the 1-based file line of the cue's time boundary.
	Line int
}

// Duration returns the cue length.
func (c Cue) Duration() time.Duration { return c.End - c.Start }

// ParseError describes an invalid subtitle file with its exact location.
type ParseError struct {
	File string
	Line int
	Msg  string
}

// Error implements the error interface as "file:line: message".
func (e *ParseError) Error() string {
	if e.File == "" {
		return fmt.Sprintf("line %d: %s", e.Line, e.Msg)
	}
	if e.Line <= 0 {
		return fmt.Sprintf("%s: %s", e.File, e.Msg)
	}
	return fmt.Sprintf("%s:%d: %s", e.File, e.Line, e.Msg)
}

// ErrEmptyFile is returned when a subtitle file has no cues.
var ErrEmptyFile = errors.New("subtitle: no cues found")

// Detect selects a format from the file extension, falling back to content.
func Detect(filename string, data []byte) Format {
	switch strings.ToLower(ext(filename)) {
	case ".vtt":
		return FormatWebVTT
	case ".srt":
		return FormatSRT
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	if bytes.HasPrefix(trimmed, []byte("WEBVTT")) {
		return FormatWebVTT
	}
	return FormatSRT
}

func ext(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i:]
	}
	return ""
}

// CheckEncoding rejects files that are not clean UTF-8 and UTF-16 BOMs.
func CheckEncoding(file string, data []byte) error {
	if len(data) >= 2 {
		if (data[0] == 0xff && data[1] == 0xfe) || (data[0] == 0xfe && data[1] == 0xff) {
			return &ParseError{File: file, Line: 1, Msg: "unsupported UTF-16 encoding; subtitles must be UTF-8"}
		}
	}
	line := 1
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		var raw []byte
		if idx < 0 {
			raw, data = data, nil
		} else {
			raw, data = data[:idx], data[idx+1:]
		}
		raw = bytes.TrimSuffix(raw, []byte("\r"))
		if !utf8.Valid(raw) {
			return &ParseError{File: file, Line: line, Msg: "invalid UTF-8 byte sequence"}
		}
		line++
	}
	return nil
}

// timeLine describes a scanned time-boundary line.
type timeLine struct {
	num int
}

// scanTimeLines returns the 1-based line numbers containing "-->".
func scanTimeLines(data []byte) []timeLine {
	var out []timeLine
	line := 1
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		var raw []byte
		if idx < 0 {
			raw, data = data, nil
		} else {
			raw, data = data[:idx], data[idx+1:]
		}
		if bytes.Contains(raw, []byte("-->")) {
			out = append(out, timeLine{num: line})
		}
		line++
	}
	return out
}

// Parse parses data, auto-detecting the format. file is used only in errors.
func Parse(file string, data []byte) ([]Cue, Format, error) {
	f := Detect(file, data)
	cues, err := ParseAs(file, data, f)
	return cues, f, err
}

// ParseAs parses data using an explicit format.
func ParseAs(file string, data []byte, f Format) ([]Cue, error) {
	if err := CheckEncoding(file, data); err != nil {
		return nil, err
	}
	var subs *astisub.Subtitles
	var err error
	switch f {
	case FormatWebVTT:
		subs, err = astisub.ReadFromWebVTT(bytes.NewReader(data))
	default:
		subs, err = astisub.ReadFromSRT(bytes.NewReader(data))
	}
	if err != nil {
		return nil, wrapAstisubError(file, err)
	}
	if subs == nil || len(subs.Items) == 0 {
		return nil, &ParseError{File: file, Line: 0, Msg: ErrEmptyFile.Error()}
	}
	lines := scanTimeLines(data)
	cues := make([]Cue, 0, len(subs.Items))
	for i, item := range subs.Items {
		line := 0
		if i < len(lines) {
			line = lines[i].num
		}
		cues = append(cues, Cue{
			Index: item.Index,
			Start: item.StartAt,
			End:   item.EndAt,
			Text:  cueText(item),
			Line:  line,
		})
	}
	if err := Validate(file, f, cues); err != nil {
		return nil, err
	}
	return cues, nil
}

func cueText(item *astisub.Item) string {
	parts := make([]string, 0, len(item.Lines))
	for _, l := range item.Lines {
		parts = append(parts, l.String())
	}
	return strings.Join(parts, "\n")
}

// wrapAstisubError converts a library error into a ParseError carrying the
// file name and, when present, the reported line number.
func wrapAstisubError(file string, err error) error {
	msg := err.Error()
	line := 0
	if i := strings.Index(msg, "line "); i >= 0 {
		rest := msg[i+len("line "):]
		j := 0
		for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
			j++
		}
		if j > 0 {
			if n, e := strconv.Atoi(rest[:j]); e == nil {
				line = n
			}
		}
	}
	msg = strings.TrimPrefix(msg, "astisub: ")
	return &ParseError{File: file, Line: line, Msg: msg}
}

// Validate applies the pipeline's subtitle invariants and reports the exact
// file and line of the first violation.
func Validate(file string, f Format, cues []Cue) error {
	seen := make(map[int]int, len(cues))
	prev := Cue{}
	havePrev := false
	for _, c := range cues {
		if c.End < c.Start {
			return &ParseError{File: file, Line: c.Line,
				Msg: fmt.Sprintf("negative cue duration %s < %s", fmtDur(c.End), fmtDur(c.Start))}
		}
		if c.End == c.Start {
			return &ParseError{File: file, Line: c.Line,
				Msg: "zero-length cue duration"}
		}
		if f == FormatSRT && c.Index > 0 {
			if firstLine, ok := seen[c.Index]; ok {
				return &ParseError{File: file, Line: c.Line,
					Msg: fmt.Sprintf("duplicate cue index %d (first seen on line %d)", c.Index, firstLine)}
			}
			seen[c.Index] = c.Line
		}
		if havePrev {
			if c.Start < prev.End {
				return &ParseError{File: file, Line: c.Line,
					Msg: fmt.Sprintf("overlapping cue range %s-%s conflicts with previous cue ending %s",
						fmtDur(c.Start), fmtDur(c.End), fmtDur(prev.End))}
			}
			if f == FormatSRT && c.Index > 0 && prev.Index > 0 && c.Index <= prev.Index {
				return &ParseError{File: file, Line: c.Line,
					Msg: fmt.Sprintf("cue index %d is not strictly after previous index %d", c.Index, prev.Index)}
			}
		}
		prev = c
		havePrev = true
	}
	return nil
}

func fmtDur(d time.Duration) string {
	ms := d.Milliseconds()
	sign := ""
	if ms < 0 {
		sign = "-"
		ms = -ms
	}
	return fmt.Sprintf("%s%d.%03ds", sign, ms/1000, ms%1000)
}

// Ticks converts a cue boundary to 90 kHz ticks.
func Ticks(d time.Duration) int64 {
	return clock.NewRat(int64(d), int64(time.Second)/clock.TicksPerSecond).Int()
}

// FromTicks converts 90 kHz ticks to a duration.
func FromTicks(t int64) time.Duration {
	return time.Duration(clock.NewRat(t*int64(time.Second), clock.TicksPerSecond).Int())
}

// SnapToFrame returns the tick value of the frame boundary nearest to ticks
// and the absolute alignment error in ticks.
func SnapToFrame(ticks int64, base clock.Base) (int64, int64) {
	frames := base.FramesForTicks(ticks)
	at := base.TicksForFrames(frames)
	err := ticks - at
	if err < 0 {
		err = -err
	}
	return at, err
}

// Shift returns cues translated by d, preserving order and text.
func Shift(cues []Cue, d time.Duration) []Cue {
	out := make([]Cue, len(cues))
	for i, c := range cues {
		c.Start += d
		c.End += d
		out[i] = c
	}
	return out
}
