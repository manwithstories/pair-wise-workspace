package ebml

import (
	"errors"
	"io"
)

// Element IDs used by the scanner and by the fixture/repack writers.
const (
	IDEBML          = 0x1A45DFA3
	IDSegment       = 0x18538067
	IDSeekHead      = 0x114D9B74
	IDInfo          = 0x1549A966
	IDTracks        = 0x1654AE6B
	IDCluster       = 0x1F43B675
	IDCues          = 0x1C53BB6B
	IDTags          = 0x1254C367
	IDAttachments   = 0x1941A469
	IDChapters      = 0x1043A770
	IDVoid          = 0xEC
	IDCRC32         = 0xBF
	IDTimecodeScale = 0x2AD7B1
	IDDuration      = 0x4489
	IDMuxingApp     = 0x4D80
	IDWritingApp    = 0x5741
	IDTrackEntry    = 0xAE
	IDTrackNumber   = 0xD7
	IDTrackUID      = 0x73C5
	IDTrackType     = 0x83
	IDCodecID       = 0x86
	IDDefaultDur    = 0x23E383
	IDName          = 0x536E
	IDLanguage      = 0x22B59C
	IDAudio         = 0xE1
	IDSampleRate    = 0xB5
	IDChannels      = 0x9F
	IDVideo         = 0xE0
	IDPixelWidth    = 0xB0
	IDPixelHeight   = 0xBA
	IDClusterTime   = 0xE7
	IDSimpleBlock   = 0xA3
	IDBlockGroup    = 0xA0
	IDBlock         = 0xA1
	IDReferenceBlk  = 0xFB
	IDBlockDuration = 0x9B
)

// Track types as defined by Matroska.
const (
	TrackVideo    = 1
	TrackAudio    = 2
	TrackSubtitle = 17
)

// Element is a decoded EBML element header.
type Element struct {
	ID         uint32
	Offset     int64 // absolute offset of the element header
	DataOffset int64 // absolute offset of the payload
	Size       int64 // payload size; -1 when unknown
	Unknown    bool
}

// End returns the exclusive end offset when the size is known, or fallback when
// it is not.
func (e Element) End(fallback int64) int64 {
	if e.Unknown || e.Size < 0 {
		return fallback
	}
	return e.DataOffset + e.Size
}

// Reader decodes element headers from a random-access source with strict
// bounds. It never allocates based on a declared element size.
type Reader struct {
	r   io.ReaderAt
	src int64
	// MaxElement is the largest payload the caller is willing to materialise.
	MaxElement int64
	hdr        [maxVINTLen*2]byte
}

// NewReader creates a reader over src bytes.
func NewReader(r io.ReaderAt, src int64) *Reader {
	return &Reader{r: r, src: src, MaxElement: 8 << 20}
}

// Size reports the total source length.
func (r *Reader) Size() int64 { return r.src }

// ReadAt reads exactly n bytes at off, failing if the range is outside the
// source or would exceed the configured element limit.
func (r *Reader) ReadAt(off, n int64) ([]byte, error) {
	if off < 0 || n < 0 || off > r.src || n > r.src-off {
		return nil, &Error{Category: catTruncated, Offset: off, Err: errors.New("range outside source")}
	}
	if r.MaxElement > 0 && n > r.MaxElement {
		return nil, &Error{Category: catLimit, Offset: off, Err: errors.New("payload exceeds element limit")}
	}
	b := make([]byte, n)
	if n == 0 {
		return b, nil
	}
	if _, err := r.r.ReadAt(b, off); err != nil {
		return nil, &Error{Category: catTruncated, Offset: off, Err: err}
	}
	return b, nil
}

// ElementAt decodes the element header at off. end is the exclusive end of the
// enclosing region used to bound unknown-size elements; pass the source size
// for top-level elements. It does not validate that the declared payload fits.
func (r *Reader) ElementAt(off, end int64) (Element, error) {
	if off < 0 || off >= end || off >= r.src {
		return Element{}, &Error{Category: catTruncated, Offset: off, Err: errors.New("header offset outside source")}
	}
	n := int64(len(r.hdr))
	if rem := r.src - off; rem < n {
		n = rem
	}
	buf := r.hdr[:n]
	if _, err := r.r.ReadAt(buf, off); err != nil && int64(len(buf)) < n {
		return Element{}, &Error{Category: catTruncated, Offset: off, Err: err}
	}
	id, il, ok := decodeID(buf)
	if !ok {
		return Element{}, newErr(catBadElementID, off, "invalid element id")
	}
	if il > 4 {
		return Element{}, newErr(catBadElementID, off, "element id longer than 4 bytes")
	}
	if int64(il) >= n {
		return Element{}, newErr(catTruncated, off, "element id truncated")
	}
	size, sl, unknown, ok := decodeSize(buf[il:])
	if !ok {
		return Element{}, newErr(catBadSize, off, "invalid size VINT")
	}
	if int64(il+sl) > int64(len(buf)) {
		return Element{}, newErr(catTruncated, off, "element header truncated")
	}
	e := Element{
		ID:         id,
		Offset:     off,
		DataOffset: off + int64(il+sl),
		Unknown:    unknown,
		Size:       -1,
	}
	if !unknown {
		if size > uint64(1<<62) {
			return Element{}, newErr(catBadSize, off, "size exceeds supported range")
		}
		e.Size = int64(size)
	}
	return e, nil
}

// TopLevelID reports whether id can appear as a direct child of Segment. It is
// used to terminate unknown-size clusters.
func TopLevelID(id uint32) bool {
	switch id {
	case IDSeekHead, IDInfo, IDTracks, IDCluster, IDCues, IDTags,
		IDAttachments, IDChapters, IDVoid, IDCRC32:
		return true
	}
	return false
}

// ClusterChildID reports whether id is a plausible direct child of Cluster.
func ClusterChildID(id uint32) bool {
	switch id {
	case IDClusterTime, IDSimpleBlock, IDBlockGroup, IDVoid, IDCRC32, IDPosition, IDPrevSize:
		return true
	}
	return false
}

const (
	IDPosition = 0xA7
	IDPrevSize = 0xAB
)
