// Package fault defines the single error model shared by the scan, stream,
// metadata and metrics subsystems. Every diagnostic carries enough
// coordinates (track, byte range, time position) that a field engineer can
// jump straight to the damaged region of a transported segment.
package fault

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Kind classifies a fault so that reports can be grouped and counted
// without string matching.
type Kind string

const (
	KindStructure     Kind = "structure"      // malformed box layout or impossible sizes
	KindTrack         Kind = "track"          // track is missing, duplicated or unusable
	KindKeyframe      Kind = "keyframe"       // keyframe interval anomaly
	KindMissingMarker Kind = "missing_marker" // sync table absent or incomplete
	KindZeroDuration  Kind = "zero_duration"  // a repetition/entry has a zero delta
	KindTimebase      Kind = "timebase"       // bad, zero or overflowing timescale
	KindNegativeTime  Kind = "negative_time"  // presentation time below media origin
	KindOverflow      Kind = "overflow"       // arithmetic left the representable range
	KindMetadata      Kind = "metadata"       // undecodable or unordered timed metadata
	KindTruncated     Kind = "truncated"      // input ends before a declared boundary
	KindGap           Kind = "gap"            // unrecoverable byte range
	KindDigest        Kind = "digest"         // index bound to a different input
	KindVersion       Kind = "version"        // index schema mismatch
	KindCanceled      Kind = "canceled"       // work stopped on request
)

// ByteRange is a half-open byte interval [Start, End) in the input file.
type ByteRange struct {
	Start uint64
	End   uint64
}

// Len returns End-Start, or 0 for an inverted range.
func (r ByteRange) Len() uint64 {
	if r.End <= r.Start {
		return 0
	}
	return r.End - r.Start
}

// IsEmpty reports whether the range covers no bytes.
func (r ByteRange) IsEmpty() bool { return r.Len() == 0 }

// Overlaps reports whether two ranges share at least one byte.
func (r ByteRange) Overlaps(o ByteRange) bool {
	return r.Start < o.End && o.Start < r.End
}

// Contains reports whether pos lies inside the range.
func (r ByteRange) Contains(pos uint64) bool { return pos >= r.Start && pos < r.End }

func (r ByteRange) String() string { return fmt.Sprintf("[%d,%d)", r.Start, r.End) }

// TimePos is a media time position. Micros is the rational-derived,
// authoritative comparison value; Ticks and Rate preserve the source
// timescale for round-tripping. Micros is only meaningful when Valid.
type TimePos struct {
	Micros int64
	Ticks  int64
	Rate   int64
	Valid  bool
}

// TimePosAt builds a time position from exact tick and rate values. The
// microsecond conversion truncates toward zero like Rescale does.
func TimePosAt(ticks, rate int64) TimePos {
	if rate <= 0 {
		return TimePos{}
	}
	return TimePos{Micros: ticks * 1_000_000 / rate, Ticks: ticks, Rate: rate, Valid: true}
}

func (p TimePos) String() string {
	if !p.Valid {
		return "t=?"
	}
	return fmt.Sprintf("t=%dus", p.Micros)
}

// Fault is one located diagnostic. A Fault with Kind trimming is still
// returned for recoverable conditions; callers inspect Severity.
type Fault struct {
	Kind     Kind
	TrackID  uint32 // 0 when the fault is not tied to a single track
	Handler  string // "vide", "soun", "text", "meta", ... when known
	Bytes    ByteRange
	Time     TimePos
	Message  string
	Severity Severity
	Err      error // wrapped cause, if any
}

// Severity separates conditions that were recovered from those that leave
// the output unusable.
type Severity int

const (
	SeverityWarning Severity = iota // handled, output still usable
	SeverityError                   // output for this range is unusable
)

func (s Severity) String() string {
	if s == SeverityError {
		return "error"
	}
	return "warn"
}

func (f Fault) Error() string {
	var b strings.Builder
	b.WriteString(string(f.Kind))
	if f.TrackID != 0 {
		fmt.Fprintf(&b, " track=%d", f.TrackID)
	}
	if f.Handler != "" {
		fmt.Fprintf(&b, " handler=%s", f.Handler)
	}
	if !f.Bytes.IsEmpty() {
		fmt.Fprintf(&b, " bytes=%s", f.Bytes)
	}
	if f.Time.Valid {
		fmt.Fprintf(&b, " %s", f.Time)
	}
	if f.Message != "" {
		b.WriteString(": ")
		b.WriteString(f.Message)
	}
	if f.Err != nil {
		b.WriteString(": ")
		b.WriteString(f.Err.Error())
	}
	return b.String()
}

func (f Fault) Unwrap() error { return f.Err }

// New builds a warning-severity fault. Use Error for unusable ranges.
func New(kind Kind, msg string) Fault {
	return Fault{Kind: kind, Message: msg, Severity: SeverityWarning}
}

// Wrap builds a warning fault around a cause.
func Wrap(kind Kind, err error, msg string) Fault {
	return Fault{Kind: kind, Message: msg, Severity: SeverityWarning, Err: err}
}

// At attaches a byte range and track coordinates, returning the fault.
func (f Fault) At(trackID uint32, handler string, r ByteRange) Fault {
	f.TrackID = trackID
	f.Handler = handler
	f.Bytes = r
	return f
}

// AtTime attaches a time position, returning the fault.
func (f Fault) AtTime(p TimePos) Fault {
	f.Time = p
	return f
}

// AsError promotes the fault to error severity.
func (f Fault) AsError() Fault {
	f.Severity = SeverityError
	return f
}

// List is an ordered collection of faults with stable ordering so that
// repeated runs over the same input produce byte-identical reports.
type List struct {
	items []Fault
}

// Add appends a fault.
func (l *List) Add(f Fault) { l.items = append(l.items, f) }

// Extend appends several faults.
func (l *List) Extend(fs []Fault) { l.items = append(l.items, fs...) }

// Len returns the number of faults.
func (l *List) Len() int { return len(l.items) }

// Items returns a copy of the underlying slice.
func (l *List) Items() []Fault { return append([]Fault(nil), l.items...) }

// Sort orders faults by byte offset, then track, then kind so that output
// is deterministic irrespective of discovery order.
func (l *List) Sort() {
	sort.SliceStable(l.items, func(i, j int) bool {
		a, b := l.items[i], l.items[j]
		if a.Bytes.Start != b.Bytes.Start {
			return a.Bytes.Start < b.Bytes.Start
		}
		if a.Bytes.End != b.Bytes.End {
			return a.Bytes.End < b.Bytes.End
		}
		if a.TrackID != b.TrackID {
			return a.TrackID < b.TrackID
		}
		return a.Kind < b.Kind
	})
}

// HasErrors reports whether any fault is error severity.
func (l *List) HasErrors() bool {
	for _, f := range l.items {
		if f.Severity == SeverityError {
			return true
		}
	}
	return false
}

// CountByKind returns how many faults of each kind were recorded.
func (l *List) CountByKind() map[Kind]int {
	m := make(map[Kind]int, len(l.items))
	for _, f := range l.items {
		m[f.Kind]++
	}
	return m
}

// CorruptRanges merges the byte ranges of error-severity faults into a
// sorted, non-overlapping list. Adjacent ranges that touch are coalesced
// so a truncated file reports one range instead of one per box.
func (l *List) CorruptRanges() []ByteRange {
	var rs []ByteRange
	for _, f := range l.items {
		if f.Severity != SeverityError || f.Bytes.IsEmpty() {
			continue
		}
		rs = append(rs, f.Bytes)
	}
	if len(rs) == 0 {
		return nil
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].Start < rs[j].Start })
	out := []ByteRange{rs[0]}
	for _, r := range rs[1:] {
		last := &out[len(out)-1]
		if r.Start <= last.End {
			if r.End > last.End {
				last.End = r.End
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

// First returns the first fault matching the kind, or false.
func (l *List) First(kind Kind) (Fault, bool) {
	for _, f := range l.items {
		if f.Kind == kind {
			return f, true
		}
	}
	return Fault{}, false
}

// ErrCanceled is returned by callers that observe context cancellation.
var ErrCanceled = errors.New("fault: operation canceled")
