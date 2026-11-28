package ebml

import (
	"errors"
	"fmt"
)

// Category values mirror errrec categories without importing it, so the
// parser can be used without a diagnostics sink.
const (
	catBadElementID = "bad_element_id"
	catBadSize      = "bad_size"
	catTruncated    = "truncated_element"
	catLimit        = "limit_exceeded"
)

// Error is returned when an EBML header cannot be decoded. Offset is always the
// byte position where decoding failed so callers can report a location even
// when the surrounding structure is garbage.
type Error struct {
	Category string
	Offset   int64
	Err      error
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s at offset %d: %v", e.Category, e.Offset, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

func newErr(cat string, off int64, msg string) *Error {
	return &Error{Category: cat, Offset: off, Err: errors.New(msg)}
}

// idLength returns the byte length encoded in the leading zero bits of b.
func idLength(b byte) int {
	switch {
	case b&0x80 != 0:
		return 1
	case b&0x40 != 0:
		return 2
	case b&0x20 != 0:
		return 3
	case b&0x10 != 0:
		return 4
	}
	return 0
}

// sizeLength returns the byte length of a size VINT. It supports up to 8 bytes.
func sizeLength(b byte) int {
	for n := 1; n <= 8; n++ {
		if b&(0x80>>(n-1)) != 0 {
			return n
		}
	}
	return 0
}

// decodeID decodes an element ID, keeping the marker bits as EBML requires for
// canonical IDs. buf must hold at least idLength(first) bytes.
func decodeID(buf []byte) (uint32, int, bool) {
	if len(buf) == 0 {
		return 0, 0, false
	}
	n := idLength(buf[0])
	if n == 0 || len(buf) < n {
		return 0, 0, false
	}
	var v uint32
	for i := 0; i < n; i++ {
		v = v<<8 | uint32(buf[i])
	}
	return v, n, true
}

// decodeSize decodes a size VINT. It returns unknown=true when every value bit
// is set, which EBML uses for unknown-length elements.
func decodeSize(buf []byte) (val uint64, n int, unknown bool, ok bool) {
	if len(buf) == 0 {
		return 0, 0, false, false
	}
	n = sizeLength(buf[0])
	if n == 0 || len(buf) < n {
		return 0, 0, false, false
	}
	v := uint64(buf[0]) & (0xFF >> uint(n))
	allOnes := v == uint64(0xFF>>uint(n))
	for i := 1; i < n; i++ {
		v = v<<8 | uint64(buf[i])
		if buf[i] != 0xFF {
			allOnes = false
		}
	}
	return v, n, allOnes, true
}

// decodeValueVINT decodes a VINT with the marker removed, used for track
// numbers inside blocks. Lengths 1..8 are accepted.
func decodeValueVINT(buf []byte) (val uint64, n int, ok bool) {
	if len(buf) == 0 {
		return 0, 0, false
	}
	n = sizeLength(buf[0])
	if n == 0 || len(buf) < n {
		return 0, 0, false
	}
	val = uint64(buf[0]) & (0xFF >> uint(n))
	for i := 1; i < n; i++ {
		val = val<<8 | uint64(buf[i])
	}
	return val, n, true
}

// maxVINTLen is the largest VINT supported by EBML (8 bytes for sizes,
// 4 bytes for element IDs).
const maxVINTLen = 8
