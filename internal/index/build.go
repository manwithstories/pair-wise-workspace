// Package index writes a chunked sparse index of calibrated events and answers
// time-range queries against it.
package index

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"

	"metaflow/internal/model"
)

// PageSize is the number of events in one index page.
const PageSize = 256

// File names inside a work directory.
const (
	PagesDirName = "pages"
	EntriesName  = "entries.bin"
	SummaryName  = "summary.json"
)

// On-disk layout: each page is a self-describing, CRC-protected blob.
//
//	page := magic[4] count[4] firstTime[8] lastTime[8] records... crc[4]
//	record := time[8] trackID[4] sourceOffset[8] sourceEnd[8] seq[8]
//	          kind[1] correction[8] anchorSeg[4] digest[32]
//	          summaryLen[4] summary[summaryLen]
const (
	pageMagic   = "MFP1"
	pageHeader  = 4 + 4 + 8 + 8
	recordFixed = 8 + 4 + 8 + 8 + 8 + 1 + 8 + 4 + 32 + 4
)

// PageMeta is the sparse directory entry of one page.
type PageMeta struct {
	Index     int   `json:"index"`
	FirstTime int64 `json:"first_time_ns"`
	LastTime  int64 `json:"last_time_ns"`
	Count     int   `json:"count"`
	Bytes     int64 `json:"bytes"`
}

// Writer appends CRC-protected pages atomically.
type Writer struct {
	dir    string
	f      *os.File
	buf    *bufio.Writer
	meta   []PageMeta
	cur    []model.Event
	count  int
	offset int64
	// OnCommit, when set, runs after a page is durably committed and before
	// any further page is written. Its error aborts the build.
	OnCommit func(page int, evs []model.Event) error
	// OnPage, when set, observes every committed page (index and count).
	OnPage func(meta PageMeta)
}

// NewWriter creates the pages directory under dir, truncating prior content.
func NewWriter(dir string) (*Writer, error) {
	pd := filepath.Join(dir, PagesDirName)
	if err := os.MkdirAll(pd, 0o755); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(pd); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(pd, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(pd, "000000.pages"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &Writer{dir: dir, f: f, buf: bufio.NewWriterSize(f, 64*1024)}, nil
}

// Reopen attaches a writer to existing pages so a resumed run can append
// after the last committed page. Any bytes past the last committed page
// (a torn write from a crash) are truncated and will be replayed.
func Reopen(dir string, committed []PageMeta) (*Writer, error) {
	pd := filepath.Join(dir, PagesDirName)
	if err := os.MkdirAll(pd, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(pd, "000000.pages")
	var off int64
	if n := len(committed); n > 0 {
		off = committed[n-1].Bytes
	}
	if err := os.Truncate(path, off); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	w := &Writer{dir: dir, f: f, buf: bufio.NewWriterSize(f, 64*1024), offset: off}
	w.meta = append(w.meta, committed...)
	for _, pm := range committed {
		w.count += pm.Count
	}
	return w, nil
}

// Add buffers one event; a full page is flushed in canonical order.
func (w *Writer) Add(ev model.Event) error {
	w.cur = append(w.cur, ev)
	if len(w.cur) >= PageSize {
		return w.FlushPage()
	}
	return nil
}

// FlushPage writes the buffered events as one page. The events are sorted by
// corrected time, track ID, source offset and sequence so the page is
// canonical for any arrival order.
func (w *Writer) FlushPage() error {
	if len(w.cur) == 0 {
		return nil
	}
	sort.Slice(w.cur, func(i, j int) bool { return less(w.cur[i], w.cur[j]) })
	evs := append([]model.Event(nil), w.cur...)
	blob, pm, err := encodePage(len(w.meta), evs)
	if err != nil {
		return err
	}
	if _, err := w.buf.Write(blob); err != nil {
		return err
	}
	pm.Bytes = w.offset + int64(len(blob))
	if err := w.buf.Flush(); err != nil {
		return err
	}
	if err := w.f.Sync(); err != nil {
		return err
	}
	if w.OnCommit != nil {
		// The page is already on disk; the callback persists it as
		// confirmed. A failure here leaves the page unconfirmed, so a resume
		// replays it and deduplicates by source offset.
		if err := w.OnCommit(pm.Index, evs); err != nil {
			return err
		}
	}
	w.offset += int64(len(blob))
	w.meta = append(w.meta, pm)
	w.count += len(evs)
	if w.OnPage != nil {
		w.OnPage(pm)
	}
	evs = nil
	w.cur = w.cur[:0]
	return nil
}

// CloseAbort closes the page file without flushing a partial page. Pages
// already committed remain durable; the checkpoint decides where a resume
// starts.
func (w *Writer) CloseAbort() error {
	if err := w.buf.Flush(); err != nil {
		w.f.Close()
		return err
	}
	return w.f.Close()
}

// Close flushes the tail page and the sparse directory.
func (w *Writer) Close() error {
	if err := w.FlushPage(); err != nil {
		return err
	}
	if err := w.f.Close(); err != nil {
		return err
	}
	return writeEntries(w.dir, w.meta)
}

// Count returns the number of committed events.
func (w *Writer) Count() int { return w.count }

// Pages returns the committed page directory.
func (w *Writer) Pages() []PageMeta { return append([]PageMeta(nil), w.meta...) }

func less(a, b model.Event) bool {
	if a.TimeNs != b.TimeNs {
		return a.TimeNs < b.TimeNs
	}
	if a.TrackID != b.TrackID {
		return a.TrackID < b.TrackID
	}
	if a.SourceOffset != b.SourceOffset {
		return a.SourceOffset < b.SourceOffset
	}
	return a.Seq < b.Seq
}

func encodePage(idx int, evs []model.Event) ([]byte, PageMeta, error) {
	var body bytes.Buffer
	body.WriteString(pageMagic)
	var n [8]byte
	binary.BigEndian.PutUint32(n[:4], uint32(len(evs)))
	body.Write(n[:4])
	binary.BigEndian.PutUint64(n[:], uint64(evs[0].TimeNs))
	body.Write(n[:8])
	binary.BigEndian.PutUint64(n[:], uint64(evs[len(evs)-1].TimeNs))
	body.Write(n[:8])
	for _, ev := range evs {
		rec, err := encodeRecord(ev)
		if err != nil {
			return nil, PageMeta{}, err
		}
		body.Write(rec)
	}
	crc := crc32.ChecksumIEEE(body.Bytes())
	var c [4]byte
	binary.BigEndian.PutUint32(c[:], crc)
	body.Write(c[:])
	return body.Bytes(), PageMeta{
		Index:     idx,
		FirstTime: evs[0].TimeNs,
		LastTime:  evs[len(evs)-1].TimeNs,
		Count:     len(evs),
	}, nil
}

func encodeRecord(ev model.Event) ([]byte, error) {
	if len(ev.Summary) > 1<<20 {
		return nil, fmt.Errorf("summary too long: %d", len(ev.Summary))
	}
	var b bytes.Buffer
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(ev.TimeNs))
	b.Write(n[:8])
	binary.BigEndian.PutUint32(n[:4], uint32(ev.TrackID))
	b.Write(n[:4])
	binary.BigEndian.PutUint64(n[:], uint64(ev.SourceOffset))
	b.Write(n[:8])
	binary.BigEndian.PutUint64(n[:], uint64(ev.SourceEnd))
	b.Write(n[:8])
	binary.BigEndian.PutUint64(n[:], uint64(ev.Seq))
	b.Write(n[:8])
	b.WriteByte(byte(ev.Kind))
	binary.BigEndian.PutUint64(n[:], uint64(ev.CorrectionNs))
	b.Write(n[:8])
	binary.BigEndian.PutUint32(n[:4], uint32(ev.AnchorSeg))
	b.Write(n[:4])
	b.Write(ev.SourceDigest[:])
	binary.BigEndian.PutUint32(n[:4], uint32(len(ev.Summary)))
	b.Write(n[:4])
	b.WriteString(ev.Summary)
	return b.Bytes(), nil
}

func writeEntries(dir string, meta []PageMeta) error {
	var b bytes.Buffer
	b.WriteString("MFE1")
	var n [8]byte
	binary.BigEndian.PutUint32(n[:4], uint32(len(meta)))
	b.Write(n[:4])
	for _, pm := range meta {
		binary.BigEndian.PutUint64(n[:], uint64(pm.FirstTime))
		b.Write(n[:8])
		binary.BigEndian.PutUint64(n[:], uint64(pm.LastTime))
		b.Write(n[:8])
		binary.BigEndian.PutUint64(n[:], uint64(pm.Bytes))
		b.Write(n[:8])
		binary.BigEndian.PutUint32(n[:4], uint32(pm.Count))
		b.Write(n[:4])
	}
	tmp := filepath.Join(dir, EntriesName+".tmp")
	if err := os.WriteFile(tmp, b.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, EntriesName))
}

// ReadEntries loads the sparse page directory.
func ReadEntries(dir string) ([]PageMeta, error) {
	data, err := os.ReadFile(filepath.Join(dir, EntriesName))
	if err != nil {
		return nil, err
	}
	if len(data) < 8 || string(data[:4]) != "MFE1" {
		return nil, errors.New("entries: bad magic")
	}
	count := int(binary.BigEndian.Uint32(data[4:8]))
	need := 8 + count*28
	if len(data) != need {
		return nil, fmt.Errorf("entries: length %d want %d", len(data), need)
	}
	out := make([]PageMeta, count)
	p := 8
	for i := range out {
		out[i].Index = i
		out[i].FirstTime = int64(binary.BigEndian.Uint64(data[p:]))
		out[i].LastTime = int64(binary.BigEndian.Uint64(data[p+8:]))
		out[i].Bytes = int64(binary.BigEndian.Uint64(data[p+16:]))
		out[i].Count = int(binary.BigEndian.Uint32(data[p+24:]))
		p += 28
	}
	return out, nil
}
