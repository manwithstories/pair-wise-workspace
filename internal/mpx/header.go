package mpx

import (
	"errors"
	"io"
	"os"
)

// Header is the decoded file header.
type Header struct {
	Version     uint16
	Flags       uint16
	Streams     []StreamDesc
	Index       []IndexEntry
	PacketCount uint32
	// HeaderBytes is the file offset at which the first packet begins.
	HeaderBytes int64
}

// trackedReader wraps a file while maintaining the absolute byte position,
// so resync seeks stay correct even though reads go through the OS.
type trackedReader struct {
	f   *os.File
	pos int64
}

func (t *trackedReader) Read(p []byte) (int, error) {
	n, err := t.f.Read(p)
	t.pos += int64(n)
	return n, err
}

func (t *trackedReader) seekAbs(off int64) error {
	if _, err := t.f.Seek(off, io.SeekStart); err != nil {
		return err
	}
	t.pos = off
	return nil
}

// ReadHeader parses the header and index block. The returned HeaderBytes
// tells callers where the packet area starts.
func ReadHeader(path string) (*Header, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := &trackedReader{f: f}
	magic := make([]byte, 4)
	if _, err := io.ReadFull(tr, magic); err != nil {
		return nil, err
	}
	if string(magic) != Magic {
		return nil, errors.New("mpx: bad container magic")
	}
	h := &Header{}
	if h.Version, err = ReadU16(tr); err != nil {
		return nil, err
	}
	if h.Flags, err = ReadU16(tr); err != nil {
		return nil, err
	}
	n, err := ReadU32(tr)
	if err != nil {
		return nil, err
	}
	h.Streams = make([]StreamDesc, 0, n)
	for i := uint32(0); i < n; i++ {
		s, err := readStream(tr)
		if err != nil {
			return nil, err
		}
		h.Streams = append(h.Streams, s)
	}
	ic, err := ReadU32(tr)
	if err != nil {
		return nil, err
	}
	h.Index = make([]IndexEntry, 0, ic)
	for i := uint32(0); i < ic; i++ {
		e, err := readIndex(tr)
		if err != nil {
			return nil, err
		}
		h.Index = append(h.Index, e)
	}
	if h.PacketCount, err = ReadU32(tr); err != nil {
		return nil, err
	}
	h.HeaderBytes = tr.pos
	return h, nil
}

func readStream(r io.Reader) (StreamDesc, error) {
	var s StreamDesc
	var err error
	if s.Type, err = ReadU8(r); err != nil {
		return s, err
	}
	if s.Channels, err = ReadU8(r); err != nil {
		return s, err
	}
	if s.SampleRate, err = ReadU32(r); err != nil {
		return s, err
	}
	if s.TimebaseNum, err = ReadU32(r); err != nil {
		return s, err
	}
	if s.TimebaseDen, err = ReadU32(r); err != nil {
		return s, err
	}
	if s.StartPts, err = ReadU64(r); err != nil {
		return s, err
	}
	if s.SampleCount, err = ReadU32(r); err != nil {
		return s, err
	}
	s.FrameLen, err = ReadU16(r)
	return s, err
}

func readIndex(r io.Reader) (IndexEntry, error) {
	var e IndexEntry
	var err error
	if e.Stream, err = ReadU8(r); err != nil {
		return e, err
	}
	if e.Offset, err = ReadU64(r); err != nil {
		return e, err
	}
	if e.Pts, err = ReadU64(r); err != nil {
		return e, err
	}
	if e.Size, err = ReadU32(r); err != nil {
		return e, err
	}
	e.CRC, err = ReadU32(r)
	return e, err
}
