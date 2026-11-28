package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"

	"archivecheck/internal/media"
)

// LoadSegments reads every committed segment into memory once, returning a
// catalogue keyed by segment ID. Callers doing many random reads (roundtrip
// and keyframe checks) use this to avoid reopening files per frame.
func LoadSegments(root string, records []SegmentFile) (map[string][]byte, map[string]SegmentFile, error) {
	data := make(map[string][]byte, len(records))
	segs := make(map[string]SegmentFile, len(records))
	for _, rec := range records {
		b, err := OpenSegment(root, rec)
		if err != nil {
			return nil, nil, err
		}
		data[rec.ID] = b
		segs[rec.ID] = rec
	}
	return data, segs, nil
}

// ReadFrameIn resolves a frame from preloaded segment bytes and verifies the
// payload digest recorded at rebuild time.
func ReadFrameIn(data map[string][]byte, segs map[string]SegmentFile, lk *Lookup, index int) ([]byte, error) {
	e, ok := lk.Get(index)
	if !ok {
		return nil, media.NewFault(media.FaultIndexOutOfRange, media.StageArchive,
			"frame %d absent from index", index).WithFrame(index)
	}
	if e.Quarantined {
		return nil, media.NewFault(media.FaultIndexOutOfRange, media.StageArchive,
			"frame %d was quarantined", index).WithFrame(index).WithRecoverable(true)
	}
	if _, ok := segs[e.SegmentID]; !ok {
		return nil, media.NewFault(media.FaultIndexCorrupt, media.StageArchive,
			"segment %q missing from catalogue", e.SegmentID).WithFrame(index)
	}
	buf := data[e.SegmentID]
	if e.Offset < 0 || e.Length <= 0 || e.Offset+e.Length > int64(len(buf)) {
		return nil, media.NewFault(media.FaultIndexOutOfRange, media.StageArchive,
			"frame %d span [%d,%d) outside segment %d bytes", index, e.Offset, e.Offset+e.Length, len(buf)).
			WithFrame(index)
	}
	payload := buf[e.Offset : e.Offset+e.Length]
	if got := media.SHA256Bytes(payload); got != e.SHA256 {
		return nil, media.NewFault(media.FaultHashMismatch, media.StageArchive,
			"frame %d digest %s != index %s", index, got, e.SHA256).
			WithFrame(index).WithRecoverable(true)
	}
	return payload, nil
}

// BundleDigest hashes the ordered (id, size, digest) triples of all committed
// segments. Two runs that wrote identical bytes produce the same digest.
func BundleDigest(records []SegmentFile) string {
	sorted := append([]SegmentFile(nil), records...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	h := sha256.New()
	for _, r := range sorted {
		h.Write([]byte(r.ID))
		h.Write([]byte{0})
		h.Write([]byte(r.SHA256))
		h.Write([]byte{0})
		var b [8]byte
		putUint64(b[:], uint64(r.Bytes))
		h.Write(b[:])
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}
