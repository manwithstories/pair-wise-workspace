// Package fixture generates the self-contained MP4 and transport samples
// used by mediascan demos and tests. Nothing is read from disk or the
// network: every byte, including pseudo-random payload padding, is derived
// from the supplied seed.
package fixture

import (
	"encoding/binary"
	"fmt"
)

// u16, u32 and u64 encode big-endian integers, matching ISO/IEC 14496-12.
func u16(v uint16) []byte {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	return b[:]
}

func u32(v uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return b[:]
}

func u64(v uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	return b[:]
}

func zeros(n int) []byte { return make([]byte, n) }

// cat concatenates byte slices without reusing the inputs.
func cat(parts ...[]byte) []byte {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	out := make([]byte, 0, n)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// box wraps a payload in a 32-bit MP4 box header.
func box(typ string, payload []byte) []byte {
	if len(typ) != 4 {
		panic(fmt.Sprintf("fixture: box type %q is not four characters", typ))
	}
	size := uint32(8 + len(payload))
	return cat(u32(size), []byte(typ), payload)
}

// fullBox wraps a payload in a version/flags FullBox header. ISO/IEC
// 14496-12 defines version as one byte followed by 24 flag bits.
func fullBox(typ string, version byte, flags uint32, payload []byte) []byte {
	head := []byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}
	return box(typ, cat(head, payload))
}

// largeBox writes a 64-bit-size header. The declared size may legitimately
// exceed the bytes actually written; the scanner must report that.
func largeBox(typ string, declared uint64, payload []byte) []byte {
	if len(typ) != 4 {
		panic(fmt.Sprintf("fixture: box type %q is not four characters", typ))
	}
	return cat(u32(1), []byte(typ), u64(declared), payload)
}

// cString encodes a NUL-terminated UTF-8 string.
func cString(s string) []byte {
	return append([]byte(s), 0)
}

// unityMatrix is the identity transformation used by tkhd and mvhd.
func unityMatrix() []byte {
	return cat(
		u32(0x00010000), u32(0), u32(0),
		u32(0), u32(0x00010000), u32(0),
		u32(0), u32(0), u32(0x40000000),
	)
}
