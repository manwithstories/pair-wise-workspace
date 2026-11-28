// Package model holds the value types exchanged between the ingest, index and
// alignment subsystems. It depends only on the clock and diagnostic models.
package model

import (
	"strconv"
	"strings"

	"archivist/internal/clock"
)

// EventType is the kind of timed archival record.
type EventType string

const (
	TypeSubtitle EventType = "subtitle"
	TypeID3      EventType = "id3"
	TypeEmsg     EventType = "emsg"
	TypeSEI      EventType = "sei"
)

// Event is one timed metadata record on a logical source track.
type Event struct {
	Key          string        // stable index key, see NewKey
	SourceDigest string        // digest of the whole source set
	Track        string        // logical track id, e.g. "meta:emsg"
	Type         EventType     // record kind
	Range        clock.Range   // half-open time range; points have Start == End
	Text         string        // payload, already validated
	File         string        // source path relative to the input root
	Offset       int64         // byte offset of the record in File
	Codec        string        // optional codec hint (h264, h265)
}

// NewKey binds a source digest, track, event type and half-open time range.
// Re-running over the same source yields the same key, so the index can reject
// duplicate admission; a different source digest never collides.
func NewKey(sourceDigest, track string, typ EventType, r clock.Range) string {
	var b strings.Builder
	b.Grow(len(sourceDigest) + len(track) + len(typ) + 48)
	b.WriteString(sourceDigest)
	b.WriteByte('|')
	b.WriteString(track)
	b.WriteByte('|')
	b.WriteString(string(typ))
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(int64(r.Start), 10))
	b.WriteByte('-')
	b.WriteString(strconv.FormatInt(int64(r.End), 10))
	return b.String()
}

// Less orders events deterministically by time, then provenance. The order is
// the archival sequence used for chunking, independent of parse order.
func Less(a, b Event) bool {
	if a.Range.Start != b.Range.Start {
		return a.Range.Start < b.Range.Start
	}
	if a.Range.End != b.Range.End {
		return a.Range.End < b.Range.End
	}
	if a.Track != b.Track {
		return a.Track < b.Track
	}
	if a.Type != b.Type {
		return a.Type < b.Type
	}
	if a.File != b.File {
		return a.File < b.File
	}
	if a.Offset != b.Offset {
		return a.Offset < b.Offset
	}
	return a.Text < b.Text
}

// SortAndDedupe drops exact key duplicates, preserving the first occurrence in
// input order, then sorts the survivors into archival order. It reports how
// many entries were removed.
func SortAndDedupe(events []Event) ([]Event, int) {
	if len(events) == 0 {
		return nil, 0
	}
	unique := make([]Event, 0, len(events))
	seen := make(map[string]struct{}, len(events))
	for _, ev := range events {
		if _, dup := seen[ev.Key]; dup {
			continue
		}
		seen[ev.Key] = struct{}{}
		unique = append(unique, ev)
	}
	sortEvents(unique)
	return unique, len(events) - len(unique)
}

func sortEvents(events []Event) {
	// Standard library sort with a total order; the slice is small relative to
	// a batch and this keeps allocation bounded.
	quickSort(events, 0, len(events)-1)
}

func quickSort(a []Event, lo, hi int) {
	for lo < hi {
		if hi-lo < 16 {
			for i := lo + 1; i <= hi; i++ {
				for j := i; j > lo && Less(a[j], a[j-1]); j-- {
					a[j], a[j-1] = a[j-1], a[j]
				}
			}
			return
		}
		mid := lo + (hi-lo)/2
		if Less(a[mid], a[lo]) {
			a[mid], a[lo] = a[lo], a[mid]
		}
		if Less(a[hi], a[lo]) {
			a[hi], a[lo] = a[lo], a[hi]
		}
		if Less(a[hi], a[mid]) {
			a[hi], a[mid] = a[mid], a[hi]
		}
		pivot := a[mid]
		i, j := lo, hi
		for i <= j {
			for Less(a[i], pivot) {
				i++
			}
			for Less(pivot, a[j]) {
				j--
			}
			if i <= j {
				a[i], a[j] = a[j], a[i]
				i++
				j--
			}
		}
		if j-lo < hi-i {
			quickSort(a, lo, j)
			lo = i
		} else {
			quickSort(a, i, hi)
			hi = j
		}
	}
}
