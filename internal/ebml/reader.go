// Package ebml parses EBML/Matroska element structure with strict
// parent-boundary enforcement. Unknown-length elements extend to their
// parent's end; truncation or overrun reports the first missing offset
// and stops the current chunk rather than guessing.
package ebml

import "fmt"

// Resource limits guarding against corrupt input causing unbounded growth.
const (
	MaxDepth       = 16
	MaxElementSize = 64 << 20  // 64 MiB per element
	MaxFileSize    = 512 << 20 // 512 MiB per input file
	UnknownSize    = int64(-1)
)

// Well-known element IDs (Matroska subset).
const (
	IDEBMLHeader  = 0x1A45DFA3
	IDSegment     = 0x18538067
	IDTracks      = 0x1654AE6B
	IDCluster     = 0x1F43B675
	IDTimestamp   = 0xE7
	IDSimpleBlock = 0xA3
	IDBlockGroup  = 0xA0
)

// Element is one parsed EBML element with resolved bounds.
type Element struct {
	ID      uint64
	Offset  int64 // absolute offset of the element ID
	DataOff int64 // absolute offset of the element payload
	Size    int64 // declared size, UnknownSize for unknown-length
	DataLen int64 // resolved payload length (bounded by parent)
	Depth   int
}

// ParseError reports the first offset where input was missing or invalid.
type ParseError struct {
	Offset int64
	Reason string
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("ebml: offset %d: %s", e.Offset, e.Reason)
}

// Reader parses EBML from byte slices under configurable limits.
type Reader struct {
	MaxDepth int
	MaxElem  int64
}

// NewReader returns a Reader with the package default limits.
func NewReader() *Reader {
	return &Reader{MaxDepth: MaxDepth, MaxElem: MaxElementSize}
}

// Parse walks the whole buffer and returns all elements in document
// order. On truncation it returns the elements parsed so far plus a
// ParseError whose Offset is the first missing byte.
func (r *Reader) Parse(data []byte) ([]Element, *ParseError) {
	if int64(len(data)) > MaxFileSize {
		return nil, &ParseError{Offset: MaxFileSize, Reason: "input exceeds file size limit"}
	}
	var out []Element
	if perr := r.parseRange(data, 0, int64(len(data)), 0, &out); perr != nil {
		return out, perr
	}
	return out, nil
}

func (r *Reader) parseRange(data []byte, start, end int64, depth int, out *[]Element) *ParseError {
	if depth > r.MaxDepth {
		return &ParseError{Offset: start, Reason: "nesting depth limit exceeded"}
	}
	pos := start
	for pos < end {
		id, idLen, perr := readVINT(data, pos, end, true)
		if perr != nil {
			return perr
		}
		size, sizeLen, unknown, perr := readSize(data, pos+idLen, end)
		if perr != nil {
			return perr
		}
		dataOff := pos + idLen + sizeLen
		dataLen := size
		if unknown {
			// Unknown-length element extends exactly to the parent boundary.
			dataLen = end - dataOff
		} else {
			if size > r.MaxElem {
				return &ParseError{Offset: pos, Reason: "element exceeds size limit"}
			}
			if dataOff+size > end {
				// First byte the element needs but the parent/file lacks.
				return &ParseError{Offset: end, Reason: fmt.Sprintf("element 0x%x truncated: need %d bytes past boundary", id, dataOff+size-end)}
			}
		}
		el := Element{ID: id, Offset: pos, DataOff: dataOff, Size: size, DataLen: dataLen, Depth: depth}
		if unknown {
			el.Size = UnknownSize
		}
		*out = append(*out, el)
		if isContainer(id) && dataLen > 0 {
			if perr := r.parseRange(data, dataOff, dataOff+dataLen, depth+1, out); perr != nil {
				return perr
			}
		}
		pos = dataOff + dataLen
	}
	return nil
}

// readVINT reads an EBML variable-length integer. When keepMarker is
// true (element IDs) the length marker bit is retained.
func readVINT(data []byte, pos, end int64, keepMarker bool) (val uint64, n int64, perr *ParseError) {
	if pos >= end {
		return 0, 0, &ParseError{Offset: pos, Reason: "missing vint first byte"}
	}
	b := data[pos]
	if b == 0 {
		return 0, 0, &ParseError{Offset: pos, Reason: "invalid vint (zero first byte)"}
	}
	n = 1
	for mask := byte(0x80); mask != 0 && b&mask == 0; mask >>= 1 {
		n++
	}
	if pos+n > end {
		return 0, 0, &ParseError{Offset: end, Reason: "truncated vint"}
	}
	val = uint64(b)
	if !keepMarker {
		val &= uint64(0xFF >> n)
	}
	for i := int64(1); i < n; i++ {
		val = val<<8 | uint64(data[pos+i])
	}
	return val, n, nil
}

// readSize reads an element size; all-ones means unknown length.
func readSize(data []byte, pos, end int64) (size int64, n int64, unknown bool, perr *ParseError) {
	val, n, perr := readVINT(data, pos, end, false)
	if perr != nil {
		return 0, 0, false, perr
	}
	if val == (uint64(1)<<(7*uint(n)))-1 {
		return 0, n, true, nil
	}
	return int64(val), n, false, nil
}

func isContainer(id uint64) bool {
	switch id {
	case IDEBMLHeader, IDSegment, IDTracks, IDCluster, IDBlockGroup:
		return true
	}
	return false
}

// Block is a media block with track number and raw (unscaled) timecode,
// ready to be mapped onto the unified timeline by the media package.
type Block struct {
	Track    uint64
	Timecode int64 // cluster timestamp + block relative timecode
	Offset   int64 // absolute offset of the block element
	DataLen  int64
}

// ExtractBlocks walks parsed elements and yields SimpleBlocks with their
// cluster-relative timecodes resolved against the enclosing cluster
// timestamp. Undecodable blocks are skipped; structural errors have
// already been reported by Parse.
func ExtractBlocks(data []byte, els []Element) []Block {
	var blocks []Block
	var clusterTS int64
	for _, el := range els {
		switch el.ID {
		case IDTimestamp:
			clusterTS = int64(readUint(data, el.DataOff, el.DataLen))
		case IDSimpleBlock:
			track, tc, ok := parseSimpleBlockHeader(data, el.DataOff, el.DataOff+el.DataLen)
			if !ok {
				continue
			}
			blocks = append(blocks, Block{
				Track:    track,
				Timecode: clusterTS + tc,
				Offset:   el.Offset,
				DataLen:  el.DataLen,
			})
		}
	}
	return blocks
}

func parseSimpleBlockHeader(data []byte, start, end int64) (track uint64, timecode int64, ok bool) {
	track, n, perr := readVINT(data, start, end, false)
	if perr != nil {
		return 0, 0, false
	}
	if start+n+2 > end {
		return 0, 0, false
	}
	tc := int64(int16(uint16(data[start+n])<<8 | uint16(data[start+n+1])))
	return track, tc, true
}

func readUint(data []byte, off, length int64) uint64 {
	var v uint64
	for i := int64(0); i < length && off+i < int64(len(data)); i++ {
		v = v<<8 | uint64(data[off+i])
	}
	return v
}
