// Package mpx implements the self-contained media container used by the
// fixture generator and the probe subsystem. The format is deterministic,
// seekable and stream-oriented:
//
//	"MPX1" | u16 version | u16 flags | u32 streamCount
//	per stream:
//	  u8 streamType (0=video stub, 1=audio) | u8 channels |
//	  u32 sampleRate | u32 timebaseNum | u32 timebaseDen |
//	  u64 startPts | u32 sampleCount | u16 frameLen
//	u32 indexCount
//	per index entry:
//	  u8 stream | u64 offset | u64 pts | u32 size | u32 crc32
//	u32 packetCount
//	packets back-to-back:
//	  u32 magic 0x4D504B31 ("MPK1") | u8 stream | u8 flags |
//	  u16 reserved | u64 pts | u32 payloadSize | payload | u32 crc32
//
// The CRC covers magic..payload. A deliberately damaged file flips payload
// bytes, truncates the final packet or removes index entries, which the
// scanner distinguishes by cross-checking index records against packet data.
package mpx

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
)

// Magic and on-wire constants.
const (
	Magic       = "MPX1"
	PacketMagic = uint32(0x4D504B31)
	Version     = uint16(1)
)

// Stream types.
const (
	StreamVideo = 0
	StreamAudio = 1
)

// Packet flags.
const (
	FlagKeyframe = 1 << 0
	FlagSparse   = 1 << 1 // sparse keyframe gap marker (video stubs)
)

// StreamDesc describes one stream in the header.
type StreamDesc struct {
	Type        uint8
	Channels    uint8
	SampleRate  uint32
	TimebaseNum uint32
	TimebaseDen uint32
	StartPts    uint64
	SampleCount uint32
	FrameLen    uint16
}

// IndexEntry is one record in the header index.
type IndexEntry struct {
	Stream uint8
	Offset uint64
	Pts    uint64
	Size   uint32
	CRC    uint32
}

// Packet is one decoded media packet.
type Packet struct {
	Stream       uint8
	Flags        uint8
	Pts          uint64
	Payload      []byte
	CRC          uint32
	Offset       int64 // byte offset of the packet magic in the file
	HeaderSize   int   // bytes from magic through payload length
	Ordinal      int64 // zero-based packet ordinal across the file
	IndexKnown   bool  // an index entry matched this packet
	IndexOrdinal int   // position within the index, -1 when absent
}

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// CRC32 returns the checksum used for packets and index records.
func CRC32(b []byte) uint32 { return crc32.Checksum(b, crcTable) }

// WriteU* / ReadU* are the fixed-width big-endian primitives.
func WriteU16(w io.Writer, v uint16) error {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	_, err := w.Write(b[:])
	return err
}

func WriteU32(w io.Writer, v uint32) error {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	_, err := w.Write(b[:])
	return err
}

func WriteU64(w io.Writer, v uint64) error {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	_, err := w.Write(b[:])
	return err
}

func WriteU8(w io.Writer, v uint8) error {
	_, err := w.Write([]byte{v})
	return err
}

func ReadU8(r io.Reader) (uint8, error) {
	var b [1]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return 0, err
	}
	return b[0], nil
}

func ReadU16(r io.Reader) (uint16, error) {
	var b [2]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint16(b[:]), nil
}

func ReadU32(r io.Reader) (uint32, error) {
	var b [4]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(b[:]), nil
}

func ReadU64(r io.Reader) (uint64, error) {
	var b [8]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(b[:]), nil
}

// ErrShortRead marks an unexpected end of file inside a structural element.
var ErrShortRead = errors.New("mpx: unexpected end of file")
