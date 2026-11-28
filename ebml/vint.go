// Package ebml is a streaming, boundary-aware EBML/Matroska parser. It
// never trusts element length fields: every read is clamped to the
// enclosing parent, unknown-length parents are walked until their own
// boundary, and truncation reports the first missing byte offset rather
// than failing with an opaque io.EOF.
package ebml

import (
	"fmt"

	"github.com/clearliu/archivectl/clock"
)

// MaxVINTBytes is the largest supported EBML variable-length integer.
// EBML allows up to 8 data octets (plus the length octet); 8 keeps every
// decoded value representable in uint64.
const MaxVINTBytes = 8

// VINT is one decoded variable-length integer together with its on-wire
// width so callers can advance the stream by the exact byte count.
type VINT struct {
	Value uint64
	Width int
	// Unknown reports the all-ones marker used for unknown-length
	// elements (e.g. a Matroska Segment with no known size).
	Unknown bool
}

// DecodeVINT reads one VINT from p. p must contain at least the leading
// octet; the function reports how many bytes the value needs so a
// short buffer can be distinguished from a corrupt marker.
func DecodeVINT(p []byte) (VINT, error) {
	if len(p) == 0 {
		return VINT{}, clock.NewFault(clock.FaultInvalidInput, -1, "ebml", "empty buffer for VINT")
	}
	first := p[0]
	width := 0
	for b := 7; b >= 0; b-- {
		if first&(1<<uint(b)) != 0 {
			width = 8 - b
			break
		}
	}
	if width == 0 {
		return VINT{}, clock.NewFault(clock.FaultInvalidInput, -1, "ebml", "VINT length octet has no marker bit: %#x", first)
	}
	if width > MaxVINTBytes {
		return VINT{}, clock.NewFault(clock.FaultInvalidInput, -1, "ebml", "VINT width %d exceeds maximum %d", width, MaxVINTBytes)
	}
	if len(p) < width {
		return VINT{}, clock.NewFault(clock.FaultInvalidInput, -1, "ebml", "VINT needs %d bytes, buffer holds %d", width, len(p))
	}
	// Clear the length marker of the leading octet.
	val := uint64(first & (0xff >> uint(width)))
	allOnes := val == uint64(0xff>>uint(width))
	for i := 1; i < width; i++ {
		val = val<<8 | uint64(p[i])
		if p[i] != 0xff {
			allOnes = false
		}
	}
	// All data bits set is the reserved unknown-length marker at any
	// width (including width 1, which renders as a single 0xFF octet).
	return VINT{Value: val, Width: width, Unknown: allOnes}, nil
}

// EncodeVINT renders value as a minimal big-endian VINT. The marker
// variant (all data bits set, used for unknown length) is produced by
// EncodeUnknownVINT.
func EncodeVINT(value uint64) []byte {
	// Largest representable value for width w is 2^(7w)-2.
	for w := 1; w <= MaxVINTBytes; w++ {
		capBits := 7 * w
		var max uint64
		if capBits >= 64 {
			max = ^uint64(0) - 1
		} else {
			max = (uint64(1) << uint(capBits)) - 2
		}
		if value <= max {
			return encodeWidth(value, w)
		}
	}
	// Unreachable for uint64 inputs; callers needing unknown length use
	// EncodeUnknownVINT explicitly.
	return encodeWidth(0, MaxVINTBytes)
}

// EncodeUnknownVINT renders the reserved unknown-length marker at width w:
// every data bit set, with the length marker in the leading octet at
// bit (8-w). E.g. width 4 renders as 0x1F 0xFF 0xFF 0xFF.
func EncodeUnknownVINT(width int) []byte {
	if width < 1 || width > MaxVINTBytes {
		width = MaxVINTBytes
	}
	out := make([]byte, width)
	for i := range out {
		out[i] = 0xff
	}
	// Keep only the marker bit in the leading octet, with all data bits
	// set beneath it: 0x80 at width 1, 0x40 at width 2, ... 0x01 at width 8.
	out[0] = 1 << uint(8-width)
	for bit := 0; bit < 8-width; bit++ {
		out[0] |= 1 << uint(bit)
	}
	return out
}

func encodeWidth(value uint64, width int) []byte {
	out := make([]byte, width)
	for i := width - 1; i >= 0; i-- {
		out[i] = byte(value & 0xff)
		value >>= 8
	}
	// Set the marker bit: at width w it is bit (8-w) of octet 0.
	out[0] |= 1 << uint(8-width)
	return out
}

// ElementID is an EBML element identifier.
type ElementID uint32

// Common Matroska/EBML identifiers needed while walking an archive.
const (
	IDEBMLHeader      ElementID = 0x1A45DFA3
	IDSegment         ElementID = 0x18538067
	IDSegmentInfo     ElementID = 0x1549A966
	IDTracks          ElementID = 0x1654AE6B
	IDTrackEntry      ElementID = 0xAE
	IDTrackNumber     ElementID = 0xD7
	IDTimecodeScale   ElementID = 0x2AD7B1
	IDDuration         ElementID = 0x4489
	IDCluster         ElementID = 0x1F43B675
	IDTimecode        ElementID = 0xE7
	IDSimpleBlock     ElementID = 0xA3
	IDBlockGroup      ElementID = 0xA0
	IDBlock           ElementID = 0xA1
)

// String gives identifiers their hex form for diagnostics and fixtures.
func (id ElementID) String() string {
	return fmt.Sprintf("0x%X", uint32(id))
}

// ElementHeader is the parsed (id, size) prefix positioned before payload.
type ElementHeader struct {
	ID       ElementID
	Size     VINT
	HeaderLen int
	// DataOffset is the absolute stream offset where payload begins.
	DataOffset int64
	// DataEnd is the absolute offset just past the payload. It is -1 for
	// unknown-length elements, whose end is defined by their parent.
	DataEnd int64
}

// HasKnownSize reports whether the element carries a concrete length.
func (h ElementHeader) HasKnownSize() bool { return !h.Size.Unknown }
