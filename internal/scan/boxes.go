// Package scan parses MP4/MOV box structure and sample boundaries from
// possibly damaged local files. It never panics on corrupt input: every
// defect is recorded as a numbered gap in the shared fault list.
package scan

import (
	"errors"
	"io"
	"math"

	"github.com/abema/go-mp4"

	"mediarc/internal/media"
)

// Box is one parsed box boundary.
type Box struct {
	Type       string
	Path       string // slash-joined ancestor chain including this box
	Offset     int64
	Size       int64 // declared size including header
	HeaderSize int64
}

func (b Box) DataOffset() int64 { return b.Offset + b.HeaderSize }
func (b Box) DataSize() int64   { return b.Size - b.HeaderSize }
func (b Box) End() int64        { return b.Offset + b.Size }

// Boxes is the flat, deterministic box map of one file, in file order.
type Boxes struct {
	FileSize int64
	All      []Box
}

// ByType returns all boxes with the given fourcc, in file order.
func (b *Boxes) ByType(t string) []Box {
	var out []Box
	for _, x := range b.All {
		if x.Type == t {
			out = append(out, x)
		}
	}
	return out
}

// containers are the box types the scanner descends into.
var containers = map[mp4.BoxType]bool{
	mp4.BoxTypeMoov(): true,
	mp4.BoxTypeTrak(): true,
	mp4.BoxTypeMdia(): true,
	mp4.BoxTypeMinf(): true,
	mp4.BoxTypeStbl(): true,
	mp4.BoxTypeEdts(): true,
	mp4.BoxTypeMvex(): true,
	mp4.BoxTypeMoof(): true,
	mp4.BoxTypeTraf(): true,
}

// errAbortScan stops the box walk after a fault that makes the declared
// structure meaningless (e.g. an overflowing box size).
var errAbortScan = errors.New("scan aborted after structural fault")

// ScanBoxes walks the box tree with go-mp4, recording every box boundary.
// Truncation, oversized declarations and out-of-range boxes are recorded as
// faults and never abort the scan with a panic; the boxes completed so far
// are always returned.
func ScanBoxes(r io.ReadSeeker, fileSize int64, fl *media.FaultList) (*Boxes, error) {
	res := &Boxes{FileSize: fileSize}
	var lastTopEnd int64
	aborted := false

	handler := func(h *mp4.ReadHandle) (interface{}, error) {
		bi := h.BoxInfo
		path := ""
		for _, p := range h.Path {
			if path != "" {
				path += "/"
			}
			path += p.String()
		}
		// Guard: declared size must be representable and non-wrapping.
		if bi.Size < bi.HeaderSize || bi.Size > uint64(math.MaxInt64) ||
			bi.Offset+bi.Size < bi.Offset || bi.Offset+bi.Size > uint64(math.MaxInt64) {
			fl.Add(media.FaultBoxSizeOverflow, 0, -1, int64(bi.Offset), -1,
				"declared box size overflows: type="+bi.Type.String())
			// The declared end is meaningless; continuing would parse
			// garbage, so stop the walk here.
			aborted = true
			return nil, errAbortScan
		}
		b := Box{
			Type:       bi.Type.String(),
			Path:       path,
			Offset:     int64(bi.Offset),
			Size:       int64(bi.Size),
			HeaderSize: int64(bi.HeaderSize),
		}
		if bi.ExtendToEOF {
			b.Size = fileSize - b.Offset
		}
		res.All = append(res.All, b)
		if len(h.Path) == 1 {
			lastTopEnd = b.End()
		}
		if !bi.ExtendToEOF && b.End() > fileSize {
			if b.Type != "mdat" {
				// A truncated mdat tail is reported precisely at sample
				// level by the sample scanner; other boxes are box faults.
				fl.Add(media.FaultBoxOutOfRange, 0, -1, b.Offset, b.End()-fileSize,
					"box extends beyond end of file: type="+b.Type)
			}
			return nil, nil
		}
		if containers[bi.Type] {
			if _, err := h.Expand(); err != nil {
				fl.Add(media.FaultBoxHeaderTruncated, 0, -1, b.DataOffset(), b.End()-b.DataOffset(),
					"container payload truncated: type="+b.Type)
			}
		}
		return nil, nil
	}

	_, err := mp4.ReadBoxStructure(r, handler)
	if err != nil && !errors.Is(err, errAbortScan) && fl.Total() == 0 {
		// Structural defects already recorded as faults explain the abort;
		// only propagate unexplained (I/O) errors.
		return res, err
	}
	// A truncated top-level box header is indistinguishable from a clean
	// EOF inside go-mp4, so detect it here: unparsed trailing bytes after
	// the last complete top-level box are a header gap.
	if !aborted && lastTopEnd < fileSize {
		fl.Add(media.FaultBoxHeaderTruncated, 0, -1, lastTopEnd, fileSize-lastTopEnd,
			"file ends inside a box header")
	}
	return res, nil
}

// UnmarshalBox reads and unmarshals the payload of one recorded box.
func UnmarshalBox(r io.ReadSeeker, b Box, dst mp4.IBox) error {
	if _, err := r.Seek(b.DataOffset(), io.SeekStart); err != nil {
		return err
	}
	_, err := mp4.Unmarshal(r, uint64(b.DataSize()), dst, mp4.Context{})
	return err
}
