package ebml

import (
	"io"

	"github.com/clearliu/archivectl/clock"
)

// Reader is a streaming, boundary-checked EBML parser over an
// io.ReadSeeker. It holds no payload in memory: callers walk element
// headers and pull bounded payloads on demand, so memory use is
// independent of archive length.
type Reader struct {
	r    io.ReadSeeker
	base int64 // absolute offset of the logical stream start
	end  int64 // absolute end offset; -1 when the stream is unbounded
	pos  int64 // absolute offset of the next unread byte
}

// NewReader wraps r and bounds it to limit bytes starting at the current
// seek position. Pass limit < 0 for an unbounded stream (used only at the
// outermost level; unknown-length children still inherit a concrete parent
// boundary wherever one exists).
func NewReader(r io.ReadSeeker, limit int64) (*Reader, error) {
	base, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, clock.NewFault(clock.FaultIO, -1, "ebml", "seek base: %v", err)
	}
	end := int64(-1)
	if limit >= 0 {
		end = base + limit
	}
	return &Reader{r: r, base: base, end: end, pos: base}, nil
}

// Remaining reports how many bytes are left inside the current boundary,
// or -1 when the boundary is unknown.
func (r *Reader) Remaining() int64 {
	if r.end < 0 {
		return -1
	}
	return r.end - r.pos
}

// Position returns the absolute stream offset of the next byte.
func (r *Reader) Position() int64 { return r.pos }

// readAt pulls exactly len(dst) bytes at absolute offset off and validates
// the request against the enclosing boundary. Truncation is reported with
// the first byte offset that cannot be satisfied.
func (r *Reader) readAt(dst []byte, off int64) error {
	if r.end >= 0 && off+int64(len(dst)) > r.end {
		// The first byte this request cannot deliver is the boundary.
		return clock.NewFault(clock.FaultInvalidInput, r.end, "ebml",
			"read of %d bytes at %d crosses boundary %d", len(dst), off, r.end)
	}
	if _, err := r.r.Seek(off, io.SeekStart); err != nil {
		return clock.NewFault(clock.FaultIO, off, "ebml", "seek: %v", err)
	}
	n, err := io.ReadFull(r.r, dst)
	if err != nil {
		if r.end < 0 && (err == io.EOF || err == io.ErrUnexpectedEOF) {
			// Unbounded stream at physical EOF: clean end signal.
			return io.EOF
		}
		// io.ErrUnexpectedEOF / io.EOF: the first byte we could not get.
		missing := off + int64(n)
		return clock.NewFault(clock.FaultInvalidInput, missing, "ebml",
			"truncated element payload, first missing offset %d", missing)
	}
	return nil
}

// readBytes allocates and returns n bytes at off (used for small headers).
func (r *Reader) readBytes(n int, off int64) ([]byte, error) {
	buf := make([]byte, n)
	if err := r.readAt(buf, off); err != nil {
		return nil, err
	}
	return buf, nil
}

// Next reads the next element header without consuming its payload. It
// returns io.EOF when the current boundary is exhausted cleanly.
func (r *Reader) Next() (*ElementHeader, error) {
	if r.end >= 0 && r.pos >= r.end {
		return nil, io.EOF
	}
	if r.end < 0 {
		// Unbounded stream: a physical EOF on the next octet is the
		// clean end of an unknown-length parent, not a corrupt ID.
		if _, err := r.r.Seek(r.pos, io.SeekStart); err != nil {
			return nil, clock.NewFault(clock.FaultIO, r.pos, "ebml", "seek: %v", err)
		}
		probe := make([]byte, 1)
		if _, err := io.ReadFull(r.r, probe); err != nil {
			return nil, io.EOF
		}
	}
	headStart := r.pos
	// Identifier: 1..4 octets. Read the first octet, then grow as needed.
	first, err := r.readBytes(1, headStart)
	if err != nil {
		return nil, err
	}
	idWidth := leadingZeroCount(first[0]) + 1
	if idWidth < 1 || idWidth > 4 {
		return nil, clock.NewFault(clock.FaultInvalidInput, headStart, "ebml",
			"illegal element ID width %d at %d", idWidth, headStart)
	}
	idRaw, err := r.readBytes(idWidth, headStart)
	if err != nil {
		return nil, err
	}
	var id uint32
	for _, b := range idRaw {
		id = id<<8 | uint32(b)
	}
	sizeStart := headStart + int64(idWidth)
	sizeFirst, err := r.readBytes(1, sizeStart)
	if err != nil {
		return nil, err
	}
	vWidth := 0
	for b := 7; b >= 0; b-- {
		if sizeFirst[0]&(1<<uint(b)) != 0 {
			vWidth = 8 - b
			break
		}
	}
	if vWidth < 1 || vWidth > MaxVINTBytes {
		return nil, clock.NewFault(clock.FaultInvalidInput, sizeStart, "ebml",
			"illegal size VINT width %d", vWidth)
	}
	sizeRaw, err := r.readBytes(vWidth, sizeStart)
	if err != nil {
		return nil, err
	}
	size, err := DecodeVINT(sizeRaw)
	if err != nil {
		return nil, clock.NewFault(clock.FaultInvalidInput, sizeStart, "ebml", "size: %v", err)
	}
	dataOff := sizeStart + int64(vWidth)
	h := &ElementHeader{
		ID:         ElementID(id),
		Size:       size,
		HeaderLen:  idWidth + vWidth,
		DataOffset: dataOff,
		DataEnd:    -1,
	}
	if !size.Unknown {
		h.DataEnd = dataOff + int64(size.Value)
		if r.end >= 0 && h.DataEnd > r.end {
			return nil, clock.NewFault(clock.FaultInvalidInput, r.end, "ebml",
				"element %s ending at %d exceeds parent boundary %d", h.ID, h.DataEnd, r.end)
		}
	}
	// Position the stream at payload start; payload reads re-seek anyway.
	r.pos = dataOff
	return h, nil
}

// Skip advances past the payload of h. Unknown-length elements cannot be
// skipped blindly and yield a fault.
func (r *Reader) Skip(h *ElementHeader) error {
	if !h.HasKnownSize() {
		return clock.NewFault(clock.FaultInvalidInput, h.DataOffset, "ebml",
			"cannot skip unknown-length element %s", h.ID)
	}
	r.pos = h.DataEnd
	return nil
}

// Payload returns the full payload of h. Intended for small leaf elements;
// block payloads use BlockReader to stay streaming.
func (r *Reader) Payload(h *ElementHeader) ([]byte, error) {
	if !h.HasKnownSize() {
		return nil, clock.NewFault(clock.FaultInvalidInput, h.DataOffset, "ebml",
			"element %s has unknown length", h.ID)
	}
	buf, err := r.readBytes(int(h.Size.Value), h.DataOffset)
	if err != nil {
		return nil, err
	}
	r.pos = h.DataEnd
	return buf, nil
}

// ChildReader bounds a new Reader to h's payload. For an unknown-length
// child the enclosing parent boundary (this reader's end) is inherited.
func (r *Reader) ChildReader(h *ElementHeader) (*Reader, error) {
	limit := int64(-1)
	if h.HasKnownSize() {
		limit = int64(h.Size.Value)
	} else if r.end >= 0 {
		limit = r.end - h.DataOffset
	}
	cr, err := NewReader(r.r, limit)
	if err != nil {
		return nil, err
	}
	// NewReader anchored at the current seek position; force the anchor.
	cr.base = h.DataOffset
	cr.pos = h.DataOffset
	if h.HasKnownSize() {
		cr.end = h.DataEnd
	} else {
		cr.end = r.end
	}
	return cr, nil
}

// Advance moves the outer stream cursor past a child element once a
// bounded child walk has finished.
func (r *Reader) Advance(h *ElementHeader) {
	if h.HasKnownSize() {
		r.pos = h.DataEnd
	}
}

func leadingZeroCount(b byte) int {
	n := 0
	for bit := 7; bit >= 0; bit-- {
		if b&(1<<uint(bit)) != 0 {
			return n
		}
		n++
	}
	return 8
}
