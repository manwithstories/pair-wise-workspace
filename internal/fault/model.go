// Package fault defines the shared error record used by every subsystem.
//
// Parsing, alignment and recovery all emit the same Record type so a single
// index gap or timestamp reset can be traced across module boundaries via the
// stable ID and Origin/Stage fields.
package fault

import (
	"fmt"
	"sort"
	"sync"
)

// Code classifies a fault. Codes are part of the report format.
type Code string

const (
	// CodeIndexGap: an index references a segment that is missing or the
	// manifest enumeration skips a sequence number. Never silently filled.
	CodeIndexGap Code = "index-gap"
	// CodeTruncated: a segment ends in the middle of a frame; the byte
	// offset of the incomplete frame is reported.
	CodeTruncated Code = "truncated-tail"
	// CodeCRC: a frame payload does not match its embedded checksum; the
	// exact byte offset of the first mismatching byte is reported.
	CodeCRC Code = "crc-mismatch"
	// CodePTSReset: timestamps move backwards on a track (rollover aside).
	CodePTSReset Code = "pts-reset"
	// CodePTSWrap: a 33-bit timestamp rollover was unwrapped.
	CodePTSWrap Code = "pts-wrap"
	// CodeDuplicatePTS: two frames on a track carry the same timestamp.
	CodeDuplicatePTS Code = "duplicate-pts"
	// CodeDiscontinuity: the source index declares an explicit
	// discontinuity between two segments of a variant.
	CodeDiscontinuity Code = "variant-discontinuity"
	// CodeBoundarySkew: shared-clock boundaries of corresponding segments
	// differ by more than the permitted one tick across variants.
	CodeBoundarySkew Code = "boundary-skew"
)

// Severity ranks how a fault is handled.
type Severity string

const (
	// SeverityRecovered: the frame/segment was repaired or skipped safely.
	SeverityRecovered Severity = "recovered"
	// SeverityQuarantined: the segment was isolated and excluded from output.
	SeverityQuarantined Severity = "quarantined"
	// SeverityBlocking: publishing must stop until the condition is cleared.
	SeverityBlocking Severity = "blocking"
)

// Record is one fault observation. JSON tags define the on-disk report format.
type Record struct {
	ID       string   `json:"id"`
	Code     Code     `json:"code"`
	Severity Severity `json:"severity"`
	Variant  string   `json:"variant"`
	Segment  string   `json:"segment,omitempty"`
	// Seq is the media sequence number, -1 when not applicable.
	Seq int64 `json:"seq"`
	// ByteOffset is the precise file offset for truncation/CRC faults,
	// -1 when the fault has no byte position.
	ByteOffset int64 `json:"fault_offset_bytes"`
	// Ticks is the shared-clock position related to the fault, -1 if none.
	Ticks int64 `json:"ticks,omitempty"`
	// Stage names the subsystem that first raised the record, e.g.
	// "source", "metadata", "align".
	Stage string `json:"stage"`
	// Trace carries later subsystem observations of the same root cause,
	// enabling cross-module tracking of index gaps and PTS resets.
	Trace []TracePoint `json:"trace,omitempty"`
	Msg   string       `json:"message"`
}

// TracePoint records a later sighting of the same fault in another module.
type TracePoint struct {
	Stage string `json:"stage"`
	Msg   string `json:"message"`
}

// Log is a concurrency-safe collection of fault records.
type Log struct {
	mu      sync.Mutex
	records []Record
	counter int
}

// New builds a record with position fields initialised to the -1 sentinel
// meaning "not applicable"; callers override the ones that apply.
func New(code Code, severity Severity, stage, msg string) Record {
	return Record{
		Code:       code,
		Severity:   severity,
		Stage:      stage,
		Msg:        msg,
		Seq:        -1,
		ByteOffset: -1,
		Ticks:      -1,
	}
}

// Add registers a record, assigns it a stable ID and returns the stored copy.
func (l *Log) Add(r Record) Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counter++
	if r.ID == "" {
		r.ID = fmt.Sprintf("F%04d", l.counter)
	}
	l.records = append(l.records, r)
	return r
}

// Trace appends a cross-module observation to an existing record.
func (l *Log) Trace(id string, p TracePoint) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.records {
		if l.records[i].ID == id {
			l.records[i].Trace = append(l.records[i].Trace, p)
			return
		}
	}
}

// Snapshot returns records ordered by ID, safe for callers to retain.
func (l *Log) Snapshot() []Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Record, len(l.records))
	copy(out, l.records)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// HasCode reports whether any record of the given code exists.
func (l *Log) HasCode(c Code) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.records {
		if r.Code == c {
			return true
		}
	}
	return false
}

// Blocking returns records whose severity blocks publishing.
func (l *Log) Blocking() []Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Record
	for _, r := range l.records {
		if r.Severity == SeverityBlocking {
			out = append(out, r)
		}
	}
	return out
}
