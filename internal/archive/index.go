package archive

import (
	"archivecheck/internal/media"
)

// IndexEntry is one randomly addressable frame position. SegmentID is empty
// when the frame was quarantined and has no payload.
type IndexEntry struct {
	Index       int    `json:"index"`
	TimeNs      int64  `json:"time_ns"`
	SegmentID   string `json:"segment_id"`
	Offset      int64  `json:"offset"`
	Length      int64  `json:"length"`
	SHA256      string `json:"sha256"`
	Quarantined bool   `json:"quarantined"`
}

// Validate checks an entry for duplicate/out-of-range indices and sane spans.
func (e IndexEntry) Validate(total int) error {
	if e.Index < 0 || e.Index >= total {
		return media.NewFault(media.FaultIndexOutOfRange, media.StageArchive,
			"index %d outside [0,%d)", e.Index, total).WithFrame(e.Index)
	}
	if e.Quarantined {
		return nil
	}
	if e.Length <= 0 || e.Offset < 0 || e.SegmentID == "" {
		return media.NewFault(media.FaultIndexCorrupt, media.StageArchive,
			"index %d has no payload span", e.Index).WithFrame(e.Index)
	}
	return nil
}

// Lookup answers random frame access from a decoded index. A corrupt index is
// detected up front; a missing index triggers a sequential rebuild by the
// caller, which records the fallback count.
type Lookup struct {
	entries []IndexEntry
	byFrame map[int]int
	total   int
}

// NewLookup validates entries and builds an in-memory position map.
func NewLookup(entries []IndexEntry, total int) (*Lookup, error) {
	l := &Lookup{entries: entries, byFrame: make(map[int]int, len(entries)), total: total}
	for i, e := range entries {
		if err := e.Validate(total); err != nil {
			return nil, err
		}
		if _, dup := l.byFrame[e.Index]; dup {
			return nil, media.NewFault(media.FaultIndexDuplicate, media.StageArchive,
				"duplicate index entry for frame %d", e.Index).WithFrame(e.Index)
		}
		l.byFrame[e.Index] = i
	}
	return l, nil
}

// Get returns the entry for a frame index.
func (l *Lookup) Get(index int) (IndexEntry, bool) {
	if i, ok := l.byFrame[index]; ok {
		return l.entries[i], true
	}
	return IndexEntry{}, false
}

// Len reports how many entries exist.
func (l *Lookup) Len() int { return len(l.entries) }

// RebuildIndex reconstructs an index sequentially by walking segment records
// in frame order, parsing the length-prefixed payloads. It returns the entries
// and the number of records that had to be skipped because their digest no
// longer matched (each such skip counts as one fallback).
func RebuildIndex(root string, records []SegmentFile, quarantined map[int]bool) ([]IndexEntry, int, error) {
	var entries []IndexEntry
	fallbacks := 0
	for _, rec := range records {
		data, err := OpenSegment(root, rec)
		if err != nil {
			return nil, fallbacks, err
		}
		pos := 0
		for k := 0; k < rec.Frames; k++ {
			if pos+8 > len(data) {
				fallbacks++
				break
			}
			n := int(int64(beUint64(data[pos:])))
			if n < 0 || pos+8+n > len(data) {
				fallbacks++
				break
			}
			idx := rec.FirstIndex + k
			if quarantined[idx] {
				pos += 8 + n
				continue
			}
			entries = append(entries, IndexEntry{
				Index: idx, SegmentID: rec.ID,
				Offset: int64(pos + 8), Length: int64(n),
				SHA256: media.SHA256Bytes(data[pos+8 : pos+8+n]),
			})
			pos += 8 + n
		}
	}
	return entries, fallbacks, nil
}

// ReadFrame extracts one payload from a segment by random index entry.
func ReadFrame(root string, l *Lookup, index int, segments map[string]SegmentFile) ([]byte, error) {
	e, ok := l.Get(index)
	if !ok {
		return nil, media.NewFault(media.FaultIndexOutOfRange, media.StageArchive,
			"frame %d absent from index", index).WithFrame(index)
	}
	if e.Quarantined {
		return nil, media.NewFault(media.FaultIndexOutOfRange, media.StageArchive,
			"frame %d was quarantined", index).WithFrame(index).WithRecoverable(true)
	}
	rec, ok := segments[e.SegmentID]
	if !ok {
		return nil, media.NewFault(media.FaultIndexCorrupt, media.StageArchive,
			"segment %q missing from catalogue", e.SegmentID).WithFrame(index)
	}
	data, err := OpenSegment(root, rec)
	if err != nil {
		return nil, err
	}
	if e.Offset+e.Length > int64(len(data)) {
		return nil, media.NewFault(media.FaultIndexOutOfRange, media.StageArchive,
			"frame %d span [%d,%d) exceeds segment %d bytes", index, e.Offset, e.Offset+e.Length, len(data)).
			WithFrame(index)
	}
	payload := data[e.Offset : e.Offset+e.Length]
	if got := media.SHA256Bytes(payload); got != e.SHA256 {
		return nil, media.NewFault(media.FaultHashMismatch, media.StageArchive,
			"frame %d digest %s != index %s", index, got, e.SHA256).
			WithFrame(index).WithRecoverable(true)
	}
	return payload, nil
}
