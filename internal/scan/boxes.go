// Package scan parses MP4 box structure and sample tables, then derives a
// keyframe / metadata / corruption index bound to the input digest.
package scan

import (
	"errors"
	"fmt"
	"io"

	"github.com/abema/go-mp4"

	"mediascan/internal/fault"
)

// Box is one parsed box with its absolute file coordinates.
type Box struct {
	Type       string
	Offset     uint64 // start of the header
	Size       uint64 // total size including the header
	HeaderSize uint64
	Payload    uint64 // absolute offset of the payload
	Depth      int
	Container  bool // the scanner expanded children inside this box
}

// Payload returns the absolute offset where the box payload starts.
func (b Box) PayloadOffset() uint64 { return b.Offset + b.HeaderSize }

// End returns the absolute offset one past the box.
func (b Box) End() uint64 { return b.Offset + b.Size }

// Scanner walks the top-level boxes and descends into the ISO container
// boxes needed for sample tables (moov/trak/mdia/minf/stbl and moof/traf).
// It never loads mdat payloads: unknown or leaf boxes only contribute
// their coordinates.
type Scanner struct {
	// MaxBoxSize bounds a single box so a corrupt 64-bit size cannot make
	// the scanner allocate or seek unbounded distances.
	MaxBoxSize uint64

	fileSize uint64 // set by Scan for nested levels
}

// DefaultMaxBoxSize is the per-box sanity ceiling used by the CLI.
const DefaultMaxBoxSize = 1 << 30 // 1 GiB

// NewScanner returns a scanner with sane bounds.
func NewScanner() *Scanner { return &Scanner{MaxBoxSize: DefaultMaxBoxSize} }

// containerTypes are the boxes the scanner descends into.
var containerTypes = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true, "stbl": true,
	"moof": true, "traf": true, "edts": true, "dinf": true, "udta": true,
	"mfra": true, "meta": true, "mvex": true, "sinf": true, "schi": true,
}

// ScanResult holds the box walk of one file.
type ScanResult struct {
	Boxes     []Box
	Faults    *fault.List
	FileSize  uint64
	TopLevels []Box // the outermost boxes in file order
	// Truncated is set when the file ended inside a declared box.
	Truncated bool
	// TruncateOffset is the byte where the input stopped, when Truncated.
	TruncateOffset uint64
}

// Scan walks the box tree of r. It stops at the first unrecoverable
// structural fault, recording it together with any partial box list so
// callers can report a located diagnostic.
func (s *Scanner) Scan(r io.ReadSeeker, fileSize uint64) *ScanResult {
	res := &ScanResult{Faults: &fault.List{}, FileSize: fileSize}
	if s.MaxBoxSize == 0 {
		s.MaxBoxSize = DefaultMaxBoxSize
	}
	s.fileSize = fileSize
	s.scanLevel(r, 0, fileSize, 0, res)
	for _, b := range res.Boxes {
		if b.Depth == 0 {
			res.TopLevels = append(res.TopLevels, b)
		}
	}
	if !res.Truncated && s.tailBytes(res, fileSize) {
		res.Truncated = true
		res.TruncateOffset = fileSize
		res.Faults.Add(fault.New(fault.KindTruncated,
			fmt.Sprintf("file ends at %d before a declared box boundary", fileSize)).
			At(0, "", fault.ByteRange{Start: s.lastBoxStart(res), End: fileSize}).AsError())
	}
	return res
}

// tailBytes reports whether the box walk stopped short of fileSize without
// having declared a fault: bytes remain that do not form a complete box.
func (s *Scanner) tailBytes(res *ScanResult, fileSize uint64) bool {
	var furthest uint64
	for _, b := range res.Boxes {
		if b.Depth != 0 {
			continue
		}
		if b.End() > furthest {
			furthest = b.End()
		}
	}
	return furthest < fileSize
}

func (s *Scanner) lastBoxStart(res *ScanResult) uint64 {
	var last uint64
	for _, b := range res.Boxes {
		if b.Depth == 0 && b.Offset > last {
			last = b.Offset
		}
	}
	return last
}

// scanLevel reads consecutive sibling boxes starting at start until limit
// or EOF. limit is an absolute file offset.
func (s *Scanner) scanLevel(r io.ReadSeeker, start, limit uint64, depth int, res *ScanResult) {
	if _, err := r.Seek(int64(start), io.SeekStart); err != nil {
		res.Faults.Add(fault.Wrap(fault.KindStructure, err, "seek failed").At(0, "", fault.ByteRange{Start: start, End: start}).AsError())
		return
	}
	pos := start
	for pos < limit {
		if _, err := r.Seek(int64(pos), io.SeekStart); err != nil {
			res.Faults.Add(fault.Wrap(fault.KindStructure, err, "seek failed").At(0, "", fault.ByteRange{Start: pos, End: pos}).AsError())
			return
		}
		bi, err := mp4.ReadBoxInfo(r)
		if err == io.EOF || errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			// A partial header at the tail of a truncated file is a
			// truncation, not box-level corruption.
			res.Truncated = true
			res.TruncateOffset = pos
			res.Faults.Add(fault.Wrap(fault.KindTruncated, err, "incomplete box header").
				At(0, "", fault.ByteRange{Start: pos, End: limit}).AsError())
			return
		}

		typ := bi.Type.String()
		b := Box{
			Type: typ, Offset: bi.Offset, Size: bi.Size, HeaderSize: bi.HeaderSize, Depth: depth,
		}
		b.Payload = bi.Offset + bi.HeaderSize

		if bi.Size < bi.HeaderSize {
			res.Faults.Add(fault.New(fault.KindStructure, fmt.Sprintf("box %s size %d smaller than header %d", typ, bi.Size, bi.HeaderSize)).
				At(0, "", fault.ByteRange{Start: bi.Offset, End: bi.Offset + bi.HeaderSize}).AsError())
			return
		}
		if bi.Size > s.MaxBoxSize {
			end := bi.Offset + bi.Size
			if end < bi.Offset {
				end = ^uint64(0)
			}
			res.Faults.Add(fault.New(fault.KindStructure,
				fmt.Sprintf("box %s declares %d bytes, above the %d limit", typ, bi.Size, s.MaxBoxSize)).
				At(0, "", fault.ByteRange{Start: bi.Offset, End: minU64(end, s.fileSize)}).AsError())
			return
		}
		end := bi.Offset + bi.Size
		if end > s.fileSize {
			// Declared end beyond EOF: the box is truncated. Record the box
			// with its declared extent so reports show which box was cut and
			// how far its header reached.
			res.Truncated = true
			res.TruncateOffset = s.fileSize
			res.Boxes = append(res.Boxes, b)
			res.Faults.Add(fault.New(fault.KindTruncated,
				fmt.Sprintf("box %s at %d declares end %d beyond file size %d", typ, bi.Offset, end, s.fileSize)).
				At(0, "", fault.ByteRange{Start: bi.Offset, End: s.fileSize}).AsError())
			return
		}

		if containerTypes[typ] && bi.Size > bi.HeaderSize {
			b.Container = true
			res.Boxes = append(res.Boxes, b)
			s.scanLevel(r, b.Payload, end, depth+1, res)
		} else {
			res.Boxes = append(res.Boxes, b)
		}
		pos = end
	}
}

func minU64(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
}
