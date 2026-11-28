// Package manifest keeps the continuous timeline ledger: every committed
// output byte range is paired with the media-time interval it covers, so any
// timestamp on the delivered timeline can be traced back to committed bytes.
package manifest

import (
	"encoding/json"
	"fmt"
	"io"
)

// Entry kinds in the ledger.
const (
	KindMedia = "media"
	KindHole  = "hole" // unrecoverable time hole, zero committed bytes
	KindEvent = "event"
)

// Entry binds one media-time interval to a committed byte range.
type Entry struct {
	Seq       int    `json:"seq"`
	Kind      string `json:"kind"`
	Track     string `json:"track"`
	StartNs   int64  `json:"start_ns"`
	EndNs     int64  `json:"end_ns"`
	ByteStart int64  `json:"byte_start"`
	ByteEnd   int64  `json:"byte_end"`
	SHA256    string `json:"sha256"` // hash of [ByteStart,ByteEnd) in the committed stream
}

// Ledger is the append-only continuous timeline account.
type Ledger struct {
	Entries []Entry `json:"entries"`
	last    map[string]int64
}

// Append validates and adds one entry. Media and hole entries must tile the
// timeline contiguously per track (each starts where the previous entry of
// the same track ended); events may interleave freely. Byte ranges must be
// non-decreasing and non-negative.
func (l *Ledger) Append(e Entry) error {
	e.Seq = len(l.Entries)
	if e.EndNs < e.StartNs {
		return fmt.Errorf("manifest: entry %d has negative duration", e.Seq)
	}
	if e.ByteStart < 0 || e.ByteEnd < e.ByteStart {
		return fmt.Errorf("manifest: entry %d has invalid byte range", e.Seq)
	}
	l.ensureLast()
	isMedia := e.Kind == KindMedia || e.Kind == KindHole
	if isMedia {
		if end, ok := l.last[e.Track]; ok && e.StartNs != end {
			return fmt.Errorf("manifest: timeline gap on track %s at entry %d", e.Track, e.Seq)
		}
	}
	if n := len(l.Entries); n > 0 && e.ByteStart < l.Entries[n-1].ByteStart {
		return fmt.Errorf("manifest: byte ranges moved backwards at entry %d", e.Seq)
	}
	l.Entries = append(l.Entries, e)
	if isMedia {
		l.last[e.Track] = e.EndNs
	}
	return nil
}

func (l *Ledger) ensureLast() {
	if l.last != nil {
		return
	}
	l.last = make(map[string]int64)
	for _, e := range l.Entries {
		if e.Kind == KindMedia || e.Kind == KindHole {
			l.last[e.Track] = e.EndNs
		}
	}
}

// Trace returns the committed byte range covering media time t. Every
// timestamp on the delivered timeline must resolve to an entry.
func (l *Ledger) Trace(t int64) (Entry, bool) {
	for _, e := range l.Entries {
		if (e.Kind == KindMedia || e.Kind == KindHole) && t >= e.StartNs && t < e.EndNs {
			return e, true
		}
	}
	return Entry{}, false
}

// AlignErrors returns, per media entry, the difference between the entry's
// start time and the media time decoded from its committed byte range. The
// caller supplies the decoder; the max of these values is the manifest
// alignment error reported in the delivery stats.
func (l *Ledger) AlignErrors(mediaTimeOf func(e Entry) int64) []int64 {
	var errs []int64
	for _, e := range l.Entries {
		if e.Kind != KindMedia {
			continue
		}
		errs = append(errs, mediaTimeOf(e)-e.StartNs)
	}
	return errs
}

// Encode writes the ledger as indented JSON.
func (l *Ledger) Encode(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(l)
}

// Decode reads a ledger written by Encode.
func Decode(r io.Reader) (*Ledger, error) {
	var l Ledger
	if err := json.NewDecoder(r).Decode(&l); err != nil {
		return nil, err
	}
	return &l, nil
}
