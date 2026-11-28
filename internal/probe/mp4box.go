package probe

import (
	"encoding/binary"
	"fmt"
	"math"
)

// Box is one MP4/ISOBMFF box located by the walker.
type Box struct {
	Type   string
	Offset int64 // absolute offset of the box header
	Size   int64 // total size including header
	Header int64 // header size (8 or 16)
}

// Payload returns the absolute offset and size of the box payload.
func (b Box) Payload() (off, size int64) { return b.Offset + b.Header, b.Size - b.Header }

// BoxError reports the first structurally invalid box.
type BoxError struct {
	Offset int64
	Detail string
}

func (e *BoxError) Error() string { return fmt.Sprintf("box at %d: %s", e.Offset, e.Detail) }

// containerBoxes are walked recursively.
var containerBoxes = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true, "stbl": true,
	"moof": true, "traf": true, "edts": true, "udta": true, "dinf": true,
}

// sampleEntrySkip: bytes before child boxes inside a sample entry.
var sampleEntrySkip = map[string]int64{
	"avc1": 78, "avc3": 78, "hvc1": 78, "hev1": 78, "mp4v": 78, "encv": 78,
	"mp4a": 28, "enca": 28,
}

// Walk iterates all boxes depth-first, validating sizes. fn returns
// false to skip descending into a container. The first size violation
// (box exceeding its parent or truncated) is returned as *BoxError.
func Walk(data []byte, fn func(b Box, depth int) bool) error {
	return walkRange(data, 0, int64(len(data)), 0, fn)
}

func walkRange(data []byte, start, end int64, depth int, fn func(b Box, depth int) bool) error {
	off := start
	for off < end {
		if end-off < 8 {
			return &BoxError{Offset: off, Detail: fmt.Sprintf("trailing %d bytes too small for a box header", end-off)}
		}
		size := int64(binary.BigEndian.Uint32(data[off:]))
		typ := string(data[off+4 : off+8])
		header := int64(8)
		switch {
		case size == 1:
			if end-off < 16 {
				return &BoxError{Offset: off, Detail: "truncated 64-bit box header"}
			}
			size = int64(binary.BigEndian.Uint64(data[off+8:]))
			header = 16
		case size == 0:
			size = end - off
		}
		if size < header {
			return &BoxError{Offset: off, Detail: fmt.Sprintf("box %q size %d smaller than header", typ, size)}
		}
		if off+size > end {
			return &BoxError{Offset: off, Detail: fmt.Sprintf("box %q size %d exceeds containing bounds by %d bytes", typ, size, off+size-end)}
		}
		b := Box{Type: typ, Offset: off, Size: size, Header: header}
		descend := fn(b, depth)
		if descend && containerBoxes[typ] {
			if err := walkRange(data, off+header, off+size, depth+1, fn); err != nil {
				return err
			}
		}
		if descend && typ == "stsd" {
			// 8-byte version/flags + entry count preamble, entries are boxes.
			if err := walkRange(data, off+header+8, off+size, depth+1, fn); err != nil {
				return err
			}
		}
		if descend {
			if skip, ok := sampleEntrySkip[typ]; ok {
				if err := walkRange(data, off+header+skip, off+size, depth+1, fn); err != nil {
					return err
				}
			}
		}
		off += size
	}
	return nil
}

// children collects the direct child boxes of the container at path.
func children(data []byte, path ...string) []Box {
	var out []Box
	var rec func(start, end int64, depth int)
	rec = func(start, end int64, depth int) {
		_ = walkRange(data, start, end, depth, func(b Box, d int) bool {
			if d < len(path) && b.Type == path[d] {
				if d == len(path)-1 {
					out = append(out, b)
					return false
				}
				return true
			}
			return false
		})
	}
	rec(0, int64(len(data)), 0)
	return out
}

// TrackInfo carries the per-track container-level fields the demuxer
// does not expose uniformly: handler type and tkhd display matrix.
type TrackInfo struct {
	Handler string
	Matrix  [9]int32
	HasClap bool
	Clap    [8]uint32
}

// Tracks extracts handler, display matrix and clean aperture per track.
func Tracks(data []byte) ([]TrackInfo, error) {
	var infos []TrackInfo
	err := Walk(data, func(b Box, depth int) bool {
		switch b.Type {
		case "tkhd":
			// tkhd precedes mdia inside trak: start a new track entry.
			off, _ := b.Payload()
			version := data[off]
			moff := off + 40
			if version == 1 {
				moff = off + 52
			}
			infos = append(infos, TrackInfo{})
			if moff+36 <= int64(len(data)) {
				for i := 0; i < 9; i++ {
					infos[len(infos)-1].Matrix[i] = int32(binary.BigEndian.Uint32(data[moff+int64(4*i):]))
				}
			}
		case "hdlr":
			off, _ := b.Payload()
			if len(infos) > 0 && off+12 <= int64(len(data)) {
				infos[len(infos)-1].Handler = string(data[off+8 : off+12])
			}
		case "clap":
			off, _ := b.Payload()
			if len(infos) > 0 && off+32 <= int64(len(data)) {
				t := &infos[len(infos)-1]
				t.HasClap = true
				for i := 0; i < 8; i++ {
					t.Clap[i] = binary.BigEndian.Uint32(data[off+int64(4*i):])
				}
			}
		}
		return true
	})
	return infos, err
}

// MatrixRotation converts a tkhd display matrix to degrees in [0, 360),
// mirroring av_display_rotation_angle semantics.
func MatrixRotation(m [9]int32) float64 {
	a, b := float64(m[0])/65536.0, float64(m[1])/65536.0
	c := float64(m[3]) / 65536.0
	scale := math.Hypot(a, c)
	if scale == 0 {
		return 0
	}
	rot := math.Atan2(b/scale, a/scale) * 180 / math.Pi
	rot -= 360 * math.Floor(rot/360+0.9/360)
	if rot != 0 && math.Abs(rot-360) < 0.1 {
		rot = 0
	}
	return -rot
}

// TfdtRef locates one tfdt box for inspection or patching.
type TfdtRef struct {
	Box     Box
	Version int
	Value   uint64
}

// Tfdts lists all tfdt boxes in fragment order.
func Tfdts(data []byte) ([]TfdtRef, error) {
	var out []TfdtRef
	err := Walk(data, func(b Box, depth int) bool {
		if b.Type != "tfdt" {
			return true
		}
		off, _ := b.Payload()
		r := TfdtRef{Box: b, Version: int(data[off])}
		if r.Version == 1 {
			r.Value = binary.BigEndian.Uint64(data[off+4:])
		} else {
			r.Value = uint64(binary.BigEndian.Uint32(data[off+4:]))
		}
		out = append(out, r)
		return true
	})
	return out, err
}
