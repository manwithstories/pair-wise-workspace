package mpx

import (
	"bytes"
	"io"
)

// RawPacket is one packet handed to the writer before offsets are known.
type RawPacket struct {
	Stream  uint8
	Flags   uint8
	Pts     uint64
	Payload []byte
}

// Writer serializes a complete mpx file in a single deterministic pass.
// The index is computed while packets are staged, then the header, index
// and packet bodies are emitted to the destination.
type Writer struct {
	w       io.Writer
	streams []StreamDesc
	index   []IndexEntry
	packets []RawPacket
}

// NewWriter creates a writer bound to w with the given stream descriptors.
func NewWriter(w io.Writer, streams []StreamDesc) *Writer {
	return &Writer{w: w, streams: streams}
}

// AddPacket stages one packet and records its prospective index entry.
func (wr *Writer) AddPacket(p RawPacket) {
	wr.packets = append(wr.packets, p)
}

// packetHeaderLen is magic(4)+stream(1)+flags(1)+reserved(2)+pts(8)+size(4).
const packetHeaderLen = 20

// packetRecord computes the on-wire CRC and total size for a packet.
func packetRecord(p RawPacket) (crc uint32, total int) {
	var buf bytes.Buffer
	WriteU32(&buf, PacketMagic)
	WriteU8(&buf, p.Stream)
	WriteU8(&buf, p.Flags)
	WriteU16(&buf, 0)
	WriteU64(&buf, p.Pts)
	WriteU32(&buf, uint32(len(p.Payload)))
	buf.Write(p.Payload)
	crc = CRC32(buf.Bytes())
	return crc, packetHeaderLen + len(p.Payload) + 4
}

// Flush writes header, index and all packets.
func (wr *Writer) Flush() error {
	if _, err := wr.w.Write([]byte(Magic)); err != nil {
		return err
	}
	if err := WriteU16(wr.w, Version); err != nil {
		return err
	}
	if err := WriteU16(wr.w, 0); err != nil { // flags
		return err
	}
	if err := WriteU32(wr.w, uint32(len(wr.streams))); err != nil {
		return err
	}
	for _, s := range wr.streams {
		if err := WriteU8(wr.w, s.Type); err != nil {
			return err
		}
		if err := WriteU8(wr.w, s.Channels); err != nil {
			return err
		}
		if err := WriteU32(wr.w, s.SampleRate); err != nil {
			return err
		}
		if err := WriteU32(wr.w, s.TimebaseNum); err != nil {
			return err
		}
		if err := WriteU32(wr.w, s.TimebaseDen); err != nil {
			return err
		}
		if err := WriteU64(wr.w, s.StartPts); err != nil {
			return err
		}
		if err := WriteU32(wr.w, s.SampleCount); err != nil {
			return err
		}
		if err := WriteU16(wr.w, s.FrameLen); err != nil {
			return err
		}
	}

	// Index record width: u8 stream + u64 offset + u64 pts + u32 size + u32 crc.
	const indexRecordLen = 25
	headerLen := 4 + 2 + 2 + 4 + len(wr.streams)*28
	indexBlockLen := 4 + len(wr.packets)*indexRecordLen
	offset := uint64(headerLen + indexBlockLen + 4)
	wr.index = make([]IndexEntry, 0, len(wr.packets))
	for _, p := range wr.packets {
		crc, total := packetRecord(p)
		wr.index = append(wr.index, IndexEntry{
			Stream: p.Stream, Offset: offset, Pts: p.Pts,
			Size: uint32(len(p.Payload)), CRC: crc,
		})
		offset += uint64(total)
	}

	if err := WriteU32(wr.w, uint32(len(wr.index))); err != nil {
		return err
	}
	for _, e := range wr.index {
		if err := WriteU8(wr.w, e.Stream); err != nil {
			return err
		}
		if err := WriteU64(wr.w, e.Offset); err != nil {
			return err
		}
		if err := WriteU64(wr.w, e.Pts); err != nil {
			return err
		}
		if err := WriteU32(wr.w, e.Size); err != nil {
			return err
		}
		if err := WriteU32(wr.w, e.CRC); err != nil {
			return err
		}
	}
	if err := WriteU32(wr.w, uint32(len(wr.packets))); err != nil {
		return err
	}
	for _, p := range wr.packets {
		if err := writePacket(wr.w, p); err != nil {
			return err
		}
	}
	return nil
}

func writePacket(w io.Writer, p RawPacket) error {
	crc, _ := packetRecord(p)
	if err := WriteU32(w, PacketMagic); err != nil {
		return err
	}
	if err := WriteU8(w, p.Stream); err != nil {
		return err
	}
	if err := WriteU8(w, p.Flags); err != nil {
		return err
	}
	if err := WriteU16(w, 0); err != nil {
		return err
	}
	if err := WriteU64(w, p.Pts); err != nil {
		return err
	}
	if err := WriteU32(w, uint32(len(p.Payload))); err != nil {
		return err
	}
	if _, err := w.Write(p.Payload); err != nil {
		return err
	}
	return WriteU32(w, crc)
}
