package archive

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"archivecheck/internal/media"
)

// Writer commits frame payloads into segments. Each segment is written to a
// temporary file, synced, then atomically renamed into place; only after the
// rename is its index record persisted. A crash mid-segment therefore leaves
// only a .tmp file behind, which a rerun discards before rewriting.
type Writer struct {
	root      string
	segFrames int
	records   []SegmentFile
}

// NewWriter prepares the bundle directories and reads any existing index.
func NewWriter(root string, segFrames int) (*Writer, error) {
	if segFrames <= 0 {
		return nil, media.NewFault(media.FaultInvalidManifest, media.StageArchive,
			"segment size %d must be positive", segFrames)
	}
	for _, sub := range []string{"segments", "index", "quarantine"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			return nil, ioFault("create "+sub+" dir", root, err)
		}
	}
	records, err := ReadIndex(indexPath(root))
	if err != nil {
		return nil, err
	}
	return &Writer{root: root, segFrames: segFrames, records: records}, nil
}

// Records returns the committed index records sorted by first frame.
func (w *Writer) Records() []SegmentFile { return w.records }

// SegmentSize is the configured frames per segment.
func (w *Writer) SegmentSize() int { return w.segFrames }

// Specs plans segments for total frames. Quarantined frames still occupy an
// index so the numbering matches the timeline sample index.
func (w *Writer) Specs(total int, timeAt func(int) int64) []SegmentSpec {
	var out []SegmentSpec
	for start := 0; start < total; start += w.segFrames {
		end := start + w.segFrames
		if end > total {
			end = total
		}
		out = append(out, SegmentSpec{
			ID:          fmt.Sprintf("%04d", len(out)),
			Frames:      end - start,
			FirstIndex:  start,
			LastIndex:   end - 1,
			FirstTimeNs: timeAt(start),
			LastTimeNs:  timeAt(end - 1),
		})
	}
	return out
}

// Prepare reconciles existing work with the plan. Verified segments are kept
// and reported in skip. Records that fail digest re-verification are dropped
// (their files removed) so they will be rewritten. Duplicate or out-of-range
// records are rejected as faults rather than silently trusted.
func (w *Writer) Prepare(specs []SegmentSpec) (skip map[string]SegmentFile, err error) {
	skip = map[string]SegmentFile{}
	byStart := map[int]SegmentSpec{}
	for _, s := range specs {
		if _, dup := byStart[s.FirstIndex]; dup {
			return nil, media.NewFault(media.FaultIndexDuplicate, media.StageArchive,
				"segment plan repeats first frame %d", s.FirstIndex)
		}
		byStart[s.FirstIndex] = s
	}
	// Structural checks come first so a duplicate or out-of-range record is
	// rejected even when its backing file is missing or corrupt.
	seen := map[int]bool{}
	specFor := make([]SegmentSpec, len(w.records))
	for i, rec := range w.records {
		spec, ok := byStart[rec.FirstIndex]
		if !ok {
			return nil, media.NewFault(media.FaultIndexOutOfRange, media.StageArchive,
				"index record %s starts at frame %d outside plan", rec.ID, rec.FirstIndex).
				WithSource(rec.Path).WithFrame(rec.FirstIndex)
		}
		if seen[rec.FirstIndex] {
			return nil, media.NewFault(media.FaultIndexDuplicate, media.StageArchive,
				"two index records start at frame %d", rec.FirstIndex).WithFrame(rec.FirstIndex)
		}
		seen[rec.FirstIndex] = true
		specFor[i] = spec
	}
	var kept []SegmentFile
	for i, rec := range w.records {
		spec := specFor[i]
		if rec.Frames != spec.Frames || rec.LastIndex != spec.LastIndex {
			// A stale plan shape invalidates the segment.
			_ = os.Remove(filepath.Join(w.root, filepath.FromSlash(rec.Path)))
			continue
		}
		if err := VerifySegment(w.root, rec); err != nil {
			if f, ok := media.AsFault(err); ok && f.Code == media.FaultHashMismatch {
				_ = os.Remove(filepath.Join(w.root, filepath.FromSlash(rec.Path)))
				continue
			}
			return nil, err
		}
		skip[rec.ID] = rec
		kept = append(kept, rec)
	}
	w.records = kept
	return skip, nil
}

// WriteSegment writes frames to a temp file while digesting, atomically
// commits it, and records its digest. The index must be flushed by the caller.
func (w *Writer) WriteSegment(spec SegmentSpec, frames [][]byte) (SegmentFile, error) {
	if len(frames) != spec.Frames {
		return SegmentFile{}, media.NewFault(media.FaultInvalidManifest, media.StageArchive,
			"segment %s: %d payloads for %d frames", spec.ID, len(frames), spec.Frames)
	}
	rel := segmentName(spec.ID)
	final, err := Resolve(w.root, rel)
	if err != nil {
		return SegmentFile{}, err
	}
	tmp := final + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return SegmentFile{}, ioFault("create segment tmp", tmp, err)
	}
	d := newDigest()
	werr := func() error {
		var hdr [8]byte
		for _, payload := range frames {
			putUint64(hdr[:], uint64(len(payload)))
			if _, err := d.Write(hdr[:]); err != nil {
				return err
			}
			if _, err := d.Write(payload); err != nil {
				return err
			}
			if _, err := f.Write(hdr[:]); err != nil {
				return err
			}
			if _, err := f.Write(payload); err != nil {
				return err
			}
		}
		return nil
	}()
	if werr != nil {
		f.Close()
		os.Remove(tmp)
		return SegmentFile{}, ioFault("write segment", rel, werr)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return SegmentFile{}, ioFault("sync segment", rel, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return SegmentFile{}, ioFault("close segment", rel, err)
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return SegmentFile{}, ioFault("rename segment", rel, err)
	}
	info, err := os.Stat(final)
	if err != nil {
		return SegmentFile{}, ioFault("stat segment", rel, err)
	}
	rec := SegmentFile{
		ID: spec.ID, Path: rel, Frames: spec.Frames,
		FirstIndex: spec.FirstIndex, LastIndex: spec.LastIndex,
		FirstTimeNs: spec.FirstTimeNs, LastTimeNs: spec.LastTimeNs,
		Bytes: info.Size(), SHA256: d.Sum(),
	}
	w.records = append(w.records, rec)
	sort.Slice(w.records, func(i, j int) bool { return w.records[i].FirstIndex < w.records[j].FirstIndex })
	return rec, nil
}

// Flush persists the index atomically.
func (w *Writer) Flush() error { return WriteIndex(indexPath(w.root), w.records) }

// QuarantineNote records a frame rejected during the run.
type QuarantineNote struct {
	Track  string `json:"track,omitempty"`
	Frame  int    `json:"frame"`
	Code   string `json:"code"`
	Source string `json:"source,omitempty"`
	Detail string `json:"detail,omitempty"`
	TimeNs int64  `json:"time_ns,omitempty"`
}

// AppendQuarantine persists one note atomically in its own file.
func (w *Writer) AppendQuarantine(note QuarantineNote, seq int) error {
	data, err := json.MarshalIndent(note, "", "  ")
	if err != nil {
		return ioFault("marshal quarantine", "", err)
	}
	rel := fmt.Sprintf("quarantine/%06d.json", seq)
	final, err := Resolve(w.root, rel)
	if err != nil {
		return err
	}
	tmp := final + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return ioFault("write quarantine", rel, err)
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return ioFault("rename quarantine", rel, err)
	}
	return nil
}

// ReadQuarantine loads all notes sorted by file name.
func ReadQuarantine(root string) ([]QuarantineNote, error) {
	dir := filepath.Join(root, "quarantine")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, ioFault("read quarantine dir", dir, err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".json" {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	out := make([]QuarantineNote, 0, len(names))
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, ioFault("read quarantine", name, err)
		}
		var n QuarantineNote
		if err := json.Unmarshal(data, &n); err != nil {
			return nil, media.NewFault(media.FaultIndexCorrupt, media.StageArchive,
				"quarantine %s is not valid JSON", name).WithSource(name).WithError(err)
		}
		out = append(out, n)
	}
	return out, nil
}
