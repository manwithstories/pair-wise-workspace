// Package ingest parses RTP/TS traces, deduplicates and reorders packets
// through a bounded jitter buffer, and recovers losses from a local repair
// record.
package ingest

import (
	"encoding/binary"
	"fmt"
	"io"

	"bcast/internal/fault"
)

// MinRTPHeader is the fixed RTP header size without CSRCs or extensions.
const MinRTPHeader = 12

// Packet is one parsed RTP datagram plus its arrival metadata.
type Packet struct {
	Seq       uint16
	Timestamp uint32
	SSRC      uint32
	Payload   []byte
	ArrivalUs int64 // arrival timestamp from the trace (bandwidth profile)
}

// Parse decodes one RTP datagram. Truncated datagrams are rejected with a
// fault of kind KindTruncated carrying the sequence context when available.
func Parse(b []byte) (Packet, error) {
	if len(b) < 2 {
		return Packet{}, fault.New(fault.KindTruncated, "ingest", -1, -1,
			fmt.Sprintf("rtp datagram too short: %d bytes", len(b)))
	}
	if b[0]>>6 != 2 {
		return Packet{}, fault.New(fault.KindCorrupt, "ingest", -1, -1,
			fmt.Sprintf("unsupported rtp version %d", b[0]>>6))
	}
	hdr := MinRTPHeader + 4*int(b[0]&0x0f)
	if b[0]&0x10 != 0 { // extension bit
		hdr += 4
	}
	if len(b) < hdr {
		seq := int64(-1)
		if len(b) >= 4 {
			seq = int64(binary.BigEndian.Uint16(b[2:4]))
		}
		return Packet{}, fault.New(fault.KindTruncated, "ingest", -1, seq,
			fmt.Sprintf("rtp datagram truncated: %d of %d header bytes", len(b), hdr))
	}
	p := Packet{
		Seq:       binary.BigEndian.Uint16(b[2:4]),
		Timestamp: binary.BigEndian.Uint32(b[4:8]),
		SSRC:      binary.BigEndian.Uint32(b[8:12]),
		Payload:   b[hdr:],
	}
	return p, nil
}

// Marshal serializes a packet as a minimal RTP datagram (no CSRC/extension).
func (p Packet) Marshal() []byte {
	b := make([]byte, MinRTPHeader+len(p.Payload))
	b[0] = 0x80 // V=2
	b[1] = 96   // dynamic payload type
	binary.BigEndian.PutUint16(b[2:4], p.Seq)
	binary.BigEndian.PutUint32(b[4:8], p.Timestamp)
	binary.BigEndian.PutUint32(b[8:12], p.SSRC)
	copy(b[MinRTPHeader:], p.Payload)
	return b
}

// traceMagic identifies a bcast RTP trace file.
const traceMagic = "BCTR"

// TraceWriter appends packets to a trace file. The number of records is
// bounded by the caller; records are fixed-header plus datagram.
type TraceWriter struct{ w io.Writer }

func NewTraceWriter(w io.Writer) (*TraceWriter, error) {
	if _, err := w.Write([]byte(traceMagic)); err != nil {
		return nil, err
	}
	return &TraceWriter{w: w}, nil
}

func (t *TraceWriter) Write(p Packet) error {
	raw := p.Marshal()
	var hdr [10]byte
	binary.BigEndian.PutUint64(hdr[0:8], uint64(p.ArrivalUs))
	binary.BigEndian.PutUint16(hdr[8:10], uint16(len(raw)))
	if _, err := t.w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := t.w.Write(raw)
	return err
}

// WriteRaw writes a pre-built (possibly corrupt) datagram, used by fixtures
// to inject truncated packets.
func (t *TraceWriter) WriteRaw(arrivalUs int64, raw []byte) error {
	var hdr [10]byte
	binary.BigEndian.PutUint64(hdr[0:8], uint64(arrivalUs))
	binary.BigEndian.PutUint16(hdr[8:10], uint16(len(raw)))
	if _, err := t.w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := t.w.Write(raw)
	return err
}

// TraceReader reads packets back from a trace file.
type TraceReader struct{ r io.Reader }

func NewTraceReader(r io.Reader) (*TraceReader, error) {
	var magic [4]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "ingest", err, "trace header unreadable")
	}
	if string(magic[:]) != traceMagic {
		return nil, fault.New(fault.KindCorrupt, "ingest", -1, -1, "bad trace magic")
	}
	return &TraceReader{r: r}, nil
}

// Read returns the next packet; io.EOF marks a clean end of trace.
func (t *TraceReader) Read() (Packet, error) {
	var hdr [10]byte
	if _, err := io.ReadFull(t.r, hdr[:]); err != nil {
		if err == io.EOF {
			return Packet{}, io.EOF
		}
		return Packet{}, fault.Wrap(fault.KindTruncated, "ingest", err, "trace record header truncated")
	}
	raw := make([]byte, binary.BigEndian.Uint16(hdr[8:10]))
	if _, err := io.ReadFull(t.r, raw); err != nil {
		return Packet{}, fault.Wrap(fault.KindTruncated, "ingest", err, "trace record payload truncated")
	}
	p, err := Parse(raw)
	if err != nil {
		return Packet{}, err
	}
	p.ArrivalUs = int64(binary.BigEndian.Uint64(hdr[0:8]))
	return p, nil
}
