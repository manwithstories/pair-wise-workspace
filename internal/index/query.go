package index

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"

	"metaflow/internal/model"
)

// Reader answers queries against committed pages.
type Reader struct {
	pages    []PageMeta
	file     *os.File
	checksum [32]byte
}

// Open loads the sparse directory and prepares random access to pages.
func Open(dir string) (*Reader, error) {
	pages, err := ReadEntries(dir)
	if err != nil {
		return nil, model.WrapError(0, model.StageIndex, model.CodeInvalidIndex, "read entries", err)
	}
	return OpenPages(dir, pages)
}

// OpenPages opens a page store with an explicit directory. Resume uses this
// with the checkpoint's page list, which is authoritative after a crash.
func OpenPages(dir string, pages []PageMeta) (*Reader, error) {
	f, err := os.Open(filepath.Join(dir, PagesDirName, "000000.pages"))
	if err != nil {
		return nil, model.WrapError(0, model.StageIndex, model.CodeInvalidIndex, "open pages", err)
	}
	return &Reader{pages: append([]PageMeta(nil), pages...), file: f}, nil
}

// Close releases the page file.
func (r *Reader) Close() error { return r.file.Close() }

// Pages returns the page directory.
func (r *Reader) Pages() []PageMeta { return append([]PageMeta(nil), r.pages...) }

// Count returns the total number of indexed events.
func (r *Reader) Count() int {
	n := 0
	for _, p := range r.pages {
		n += p.Count
	}
	return n
}

// Range returns all events with FirstTime <= t <= LastTime, ordered by the
// canonical event order. Only pages whose sparse span intersects [from,to]
// are read.
func (r *Reader) Range(from, to int64) ([]model.Event, error) {
	var out []model.Event
	for _, p := range r.pages {
		if p.LastTime < from || p.FirstTime > to {
			continue
		}
		evs, err := r.readPage(p)
		if err != nil {
			return nil, err
		}
		for _, ev := range evs {
			if ev.TimeNs >= from && ev.TimeNs <= to {
				out = append(out, ev)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return less(out[i], out[j]) })
	return out, nil
}

// At returns every event exactly at t.
func (r *Reader) At(t int64) ([]model.Event, error) { return r.Range(t, t) }

// EachPage streams every page's events in page order.
func (r *Reader) EachPage(fn func(page int, evs []model.Event) error) error {
	for _, p := range r.pages {
		evs, err := r.readPage(p)
		if err != nil {
			return err
		}
		if err := fn(p.Index, evs); err != nil {
			return err
		}
	}
	return nil
}

// All streams every event by page order.
func (r *Reader) All(fn func(model.Event) error) error {
	for _, p := range r.pages {
		evs, err := r.readPage(p)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			if err := fn(ev); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Reader) readPage(pm PageMeta) ([]model.Event, error) {
	if pm.Count < 0 || pm.Count > PageSize {
		return nil, errInvalid(pm.Index, 0, "page count out of range")
	}
	start := int64(0)
	if pm.Index > 0 {
		start = r.pages[pm.Index-1].Bytes
	}
	n := pm.Bytes - start
	if n < pageHeader+4 {
		return nil, errInvalid(pm.Index, start, "page shorter than header")
	}
	buf := make([]byte, n)
	if _, err := r.file.ReadAt(buf, start); err != nil {
		return nil, model.WrapError(0, model.StageIndex, model.CodeInvalidIndex,
			fmt.Sprintf("read page %d", pm.Index), err).WithOffset(start)
	}
	if string(buf[:4]) != pageMagic {
		return nil, errInvalid(pm.Index, start, "bad page magic")
	}
	want := crc32.ChecksumIEEE(buf[:len(buf)-4])
	if got := binary.BigEndian.Uint32(buf[len(buf)-4:]); got != want {
		return nil, errInvalid(pm.Index, start, "page checksum mismatch")
	}
	p := 4
	_ = binary.BigEndian.Uint32(buf[p:])
	p += 4 + 16
	evs := make([]model.Event, 0, pm.Count)
	for i := 0; i < pm.Count; i++ {
		ev, used, err := decodeRecord(buf[p:], pm.Index, start)
		if err != nil {
			return nil, err
		}
		p += used
		evs = append(evs, ev)
	}
	if p != len(buf)-4 {
		return nil, errInvalid(pm.Index, start, "page has trailing bytes")
	}
	return evs, nil
}

func decodeRecord(b []byte, page int, pageStart int64) (model.Event, int, error) {
	if len(b) < recordFixed {
		return model.Event{}, 0, errInvalid(page, pageStart, "truncated record")
	}
	var ev model.Event
	q := 0
	ev.TimeNs = int64(binary.BigEndian.Uint64(b[q:]))
	q += 8
	ev.TrackID = int(int32(binary.BigEndian.Uint32(b[q:])))
	q += 4
	ev.SourceOffset = int64(binary.BigEndian.Uint64(b[q:]))
	q += 8
	ev.SourceEnd = int64(binary.BigEndian.Uint64(b[q:]))
	q += 8
	ev.Seq = int64(binary.BigEndian.Uint64(b[q:]))
	q += 8
	ev.Kind = model.Kind(b[q])
	q++
	ev.CorrectionNs = int64(binary.BigEndian.Uint64(b[q:]))
	q += 8
	ev.AnchorSeg = int(int32(binary.BigEndian.Uint32(b[q:])))
	q += 4
	copy(ev.SourceDigest[:], b[q:q+32])
	q += 32
	slen := int(binary.BigEndian.Uint32(b[q:]))
	q += 4
	if slen < 0 || len(b)-q < slen {
		return model.Event{}, 0, errInvalid(page, pageStart, "record summary overruns page")
	}
	ev.Summary = string(b[q : q+slen])
	q += slen
	return ev, q, nil
}

func errInvalid(page int, off int64, msg string) *model.MediaError {
	return model.NewError(0, model.StageIndex, model.CodeInvalidIndex,
		fmt.Sprintf("page %d: %s", page, msg)).WithOffset(off)
}
