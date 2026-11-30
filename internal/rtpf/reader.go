// Package rtpf reads the RTPF v1 container used by the archive fixtures and
// reorders RTP records by sequence number before they reach the pipeline.
package rtpf

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"archivectl/internal/model"
)

// Magic is the five byte RTPF v1 file prefix.
var Magic = []byte{'R', 'T', 'P', 'F', 1}

// MaxPacketSize bounds a single record payload (1 MiB).
const MaxPacketSize = 1 << 20

// ErrTruncated reports a final record that is shorter than its declared length.
var ErrTruncated = errors.New("rtpf: truncated record")

// Kind distinguishes RTP media packets from RTCP control packets.
type Kind uint8

const (
	KindRTP  Kind = 1
	KindRTCP Kind = 2
)

// SenderReport is the subset of an RTCP SR needed for clock mapping.
type SenderReport struct {
	SSRC         uint32
	NTP          uint64
	RTPTimestamp uint32
	PacketCount  uint32
	OctetCount   uint32
}

// Packet is a validated RTP or RTCP packet.
type Packet struct {
	Kind      Kind
	Raw       []byte
	PT        uint8
	Marker    bool
	Seq       uint16
	Timestamp uint32
	SSRC      uint32
	Payload   []byte
	SR        *SenderReport
}

// Record pairs a packet with its original receive sequence number.
type Record struct {
	RecvSeq uint64
	Packet  *Packet
	Fault   *model.Fault
}

// Reader decodes the record framing. Corrupt per-packet headers are reported
// as recoverable records; framing problems stop the stream.
type Reader struct {
	br      *bufio.Reader
	recv    uint64
	stopped error
}

// NewReader validates the file magic.
func NewReader(r io.Reader) (*Reader, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	hdr := make([]byte, len(Magic))
	if _, err := io.ReadFull(br, hdr); err != nil {
		seq := uint64(0)
		return nil, &model.UnrecoverableError{
			Fault: model.NewFault(model.ClassCorruptHeader, &seq, "short file magic"),
			Err:   err,
		}
	}
	for i := range Magic {
		if hdr[i] != Magic[i] {
			seq := uint64(0)
			return nil, &model.UnrecoverableError{
				Fault: model.NewFault(model.ClassCorruptHeader, &seq, fmt.Sprintf("bad magic %x", hdr)),
			}
		}
	}
	return &Reader{br: br}, nil
}

// Next returns the next record. io.EOF marks a clean end, ErrTruncated a
// recoverable incomplete tail.
func (r *Reader) Next() (*Record, error) {
	if r.stopped != nil {
		return nil, r.stopped
	}
	r.recv++
	recvSeq := r.recv
	var hdr [12]byte
	n, err := io.ReadFull(r.br, hdr[:])
	if err == io.EOF && n == 0 {
		r.stopped = io.EOF
		return nil, io.EOF
	}
	if err != nil {
		r.stopped = io.EOF
		return nil, truncation(recvSeq, err)
	}
	length := binary.BigEndian.Uint32(hdr[8:12])
	if length == 0 || length > MaxPacketSize {
		r.stopped = io.EOF
		return nil, &model.UnrecoverableError{
			Fault: model.NewFault(model.ClassIllegalLength, &recvSeq,
				fmt.Sprintf("record length %d outside (0,%d]", length, MaxPacketSize)),
		}
	}
	raw := make([]byte, length)
	if _, err := io.ReadFull(r.br, raw); err != nil {
		r.stopped = io.EOF
		return nil, truncation(recvSeq, err)
	}
	rec := &Record{RecvSeq: recvSeq}
	pkt, perr := Parse(raw)
	if perr != nil {
		f := model.NewFault(model.ClassCorruptHeader, &recvSeq, perr.Error())
		rec.Fault = &f
		return rec, nil
	}
	rec.Packet = pkt
	return rec, nil
}

func truncation(recvSeq uint64, err error) error {
	f := model.NewFault(model.ClassTruncatedTail, &recvSeq, "incomplete record at end of input")
	return &TruncatedError{Fault: f, Err: unwrapEOF(err)}
}

// TruncatedError is recoverable: every complete record before it was returned.
type TruncatedError struct {
	Fault model.Fault
	Err   error
}

func (e *TruncatedError) Error() string {
	return fmt.Sprintf("%s (recv %d): %v", ErrTruncated, *e.Fault.RecvSeq, e.Err)
}
func (e *TruncatedError) Unwrap() error { return e.Err }

func unwrapEOF(err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return ErrTruncated
	}
	return err
}

// Parse validates a single RTP/RTCP packet and extracts its header fields.
func Parse(b []byte) (*Packet, error) {
	if len(b) < 2 {
		return nil, fmt.Errorf("packet too short: %d", len(b))
	}
	if b[0]>>6 != 2 {
		return nil, fmt.Errorf("unsupported version %d", b[0]>>6)
	}
	if pt := b[1]; pt >= 192 && pt <= 223 {
		return parseRTCP(b, pt)
	}
	return parseRTP(b, b[1]&0x7f)
}

func parseRTP(b []byte, pt uint8) (*Packet, error) {
	if len(b) < 12 {
		return nil, fmt.Errorf("rtp too short: %d", len(b))
	}
	cc := int(b[0] & 0x0f)
	ext := b[0]&0x10 != 0
	pad := b[0]&0x20 != 0
	off := 12 + cc*4
	if off > len(b) {
		return nil, fmt.Errorf("rtp csrc overflow")
	}
	if ext {
		if off+4 > len(b) {
			return nil, fmt.Errorf("rtp extension overflow")
		}
		extLen := int(binary.BigEndian.Uint16(b[off+2:off+4])) * 4
		off += 4 + extLen
		if off > len(b) {
			return nil, fmt.Errorf("rtp extension payload overflow")
		}
	}
	end := len(b)
	if pad {
		if end <= off {
			return nil, fmt.Errorf("rtp padding overflow")
		}
		padLen := int(b[end-1])
		if padLen == 0 || end-padLen < off {
			return nil, fmt.Errorf("rtp invalid padding")
		}
		end -= padLen
	}
	return &Packet{
		Kind:      KindRTP,
		Raw:       b,
		PT:        pt,
		Marker:    b[1]&0x80 != 0,
		Seq:       binary.BigEndian.Uint16(b[2:4]),
		Timestamp: binary.BigEndian.Uint32(b[4:8]),
		SSRC:      binary.BigEndian.Uint32(b[8:12]),
		Payload:   b[off:end],
	}, nil
}

func parseRTCP(b []byte, pt uint8) (*Packet, error) {
	if len(b) < 4 {
		return nil, fmt.Errorf("rtcp too short: %d", len(b))
	}
	declared := (int(binary.BigEndian.Uint16(b[2:4])) + 1) * 4
	if declared > len(b) || declared < 8 {
		return nil, fmt.Errorf("rtcp length %d invalid for %d bytes", declared, len(b))
	}
	p := &Packet{Kind: KindRTCP, Raw: b, PT: pt}
	if pt != 200 {
		return p, nil
	}
	if declared < 28 {
		return nil, fmt.Errorf("rtcp sender report too short: %d", declared)
	}
	ssrc := binary.BigEndian.Uint32(b[4:8])
	ntp := binary.BigEndian.Uint64(b[8:16])
	rtp := binary.BigEndian.Uint32(b[16:20])
	p.SSRC = ssrc
	p.SR = &SenderReport{
		SSRC:         ssrc,
		NTP:          ntp,
		RTPTimestamp: rtp,
		PacketCount:  binary.BigEndian.Uint32(b[20:24]),
		OctetCount:   binary.BigEndian.Uint32(b[24:28]),
	}
	return p, nil
}
