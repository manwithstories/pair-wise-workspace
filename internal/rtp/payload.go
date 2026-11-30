// Package rtp depacketizes H.264 and Opus RTP payloads into access units.
// Lost sequence ranges are carried on the access unit so the decoder can treat
// the resulting damage as recoverable media errors.
package rtp

import (
	"errors"
	"fmt"

	"archivectl/internal/rtpf"
)

// StreamKind identifies the payload carried by an SSRC.
type StreamKind string

const (
	Video StreamKind = "video"
	Audio StreamKind = "audio"
)

// AccessUnit is one decodable unit with its source receive sequence numbers.
type AccessUnit struct {
	Kind        StreamKind
	SSRC        uint32
	RTPTS       uint32
	Data        []byte // Annex B for H.264, raw Opus frame for audio
	Key         bool
	RecvSeqs    []uint64
	LostGap     bool
	Packets     int
	PayloadSize int
	Marker      bool
}

// ErrUnsupported reports an unknown payload type.
var ErrUnsupported = errors.New("rtp: unsupported payload type")

// Depacketizer aggregates RTP packets of one SSRC into access units.
type Depacketizer struct {
	kind    StreamKind
	pt      uint8
	cur     *AccessUnit
	nalBuf  []byte
	fuOpen  bool
	lastSeq uint16
	seenSeq bool
}

// NewDepacketizer builds a depacketizer for a payload type.
func NewDepacketizer(kind StreamKind, payloadType uint8) *Depacketizer {
	return &Depacketizer{kind: kind, pt: payloadType}
}

// PayloadType returns the expected RTP payload type.
func (d *Depacketizer) PayloadType() uint8 { return d.pt }

// Push consumes one reordered RTP record and returns any completed units.
func (d *Depacketizer) Push(rec *rtpf.Record) ([]*AccessUnit, error) {
	if rec == nil || rec.Packet == nil {
		return nil, nil
	}
	p := rec.Packet
	if p.Kind != rtpf.KindRTP || p.PT != d.pt {
		return nil, nil
	}
	var out []*AccessUnit
	if d.seenSeq {
		delta := int16(p.Seq - d.lastSeq)
		if delta > 1 {
			if d.cur != nil {
				d.cur.LostGap = true
			}
			// Lost packets still need an emitted marker; keep the gap on the
			// current unit so the decoder error is recoverable and traceable.
		}
	}
	d.lastSeq = p.Seq
	d.seenSeq = true

	switch d.kind {
	case Audio:
		au := &AccessUnit{Kind: Audio, SSRC: p.SSRC, RTPTS: p.Timestamp, Data: append([]byte(nil), p.Payload...),
			RecvSeqs: []uint64{rec.RecvSeq}, Packets: 1, PayloadSize: len(p.Payload), Marker: p.Marker}
		out = append(out, au)
	case Video:
		us, err := d.pushH264(p, rec.RecvSeq)
		if err != nil {
			return nil, err
		}
		out = append(out, us...)
	default:
		return nil, ErrUnsupported
	}
	return out, nil
}

// pushH264 reassembles single NAL, STAP-A and FU-A packets.
func (d *Depacketizer) pushH264(p *rtpf.Packet, recv uint64) ([]*AccessUnit, error) {
	if len(p.Payload) == 0 {
		return nil, fmt.Errorf("rtp: empty h264 payload")
	}
	if d.cur == nil {
		d.cur = &AccessUnit{Kind: Video, SSRC: p.SSRC, RTPTS: p.Timestamp}
	}
	if d.cur.RTPTS != p.Timestamp && len(d.cur.Data) > 0 {
		// Timestamp change without a marker: flush the current unit.
		out := []*AccessUnit{d.finish()}
		d.cur = &AccessUnit{Kind: Video, SSRC: p.SSRC, RTPTS: p.Timestamp}
		rest, err := d.pushH264(p, recv)
		if err != nil {
			return out, err
		}
		return append(out, rest...), nil
	}
	nalType := p.Payload[0] & 0x1f
	switch {
	case nalType == 28: // FU-A
		if len(p.Payload) < 2 {
			return nil, fmt.Errorf("rtp: short fu-a")
		}
		hdr := p.Payload[1]
		if hdr&0x80 != 0 {
			d.nalBuf = d.nalBuf[:0]
			d.fuOpen = true
			d.cur.Key = d.cur.Key || (hdr&0x1f) == 5
			d.appendNALHeader(p.Payload[0], hdr)
		}
		if !d.fuOpen {
			// Continuation without a start fragment: drop it.
			return nil, nil
		}
		d.nalBuf = append(d.nalBuf, p.Payload[2:]...)
		d.cur.add(p, recv)
		if hdr&0x40 != 0 {
			d.flushNAL()
		}
	case nalType == 24: // STAP-A
		off := 1
		for off+2 <= len(p.Payload) {
			size := int(p.Payload[off])<<8 | int(p.Payload[off+1])
			off += 2
			if off+size > len(p.Payload) {
				return nil, fmt.Errorf("rtp: stap-a overflow")
			}
			d.appendNAL(p.Payload[off : off+size])
			off += size
		}
		d.cur.add(p, recv)
		d.flushNAL()
	case nalType >= 1 && nalType <= 23:
		d.cur.Key = d.cur.Key || nalType == 5
		d.appendNAL(p.Payload)
		d.cur.add(p, recv)
		d.flushNAL()
	default:
		// SPS/PPS-less payload types or unsupported aggregation: skip.
	}
	var out []*AccessUnit
	if p.Marker {
		out = append(out, d.finish())
	}
	return out, nil
}

func (d *Depacketizer) appendNALHeader(indicator, fuHdr byte) {
	nal := (indicator & 0xe0) | (fuHdr & 0x1f)
	d.nalBuf = append(d.nalBuf, nal)
}

func (d *Depacketizer) appendNAL(nal []byte) {
	d.nalBuf = append(d.nalBuf, nal...)
}

func (d *Depacketizer) flushNAL() {
	if len(d.nalBuf) == 0 {
		return
	}
	d.cur.Data = append(d.cur.Data, 0, 0, 0, 1)
	d.cur.Data = append(d.cur.Data, d.nalBuf...)
	// SPS/PPS presence also marks a decodable starting point.
	typ := d.nalBuf[0] & 0x1f
	if typ == 7 || typ == 5 {
		d.cur.Key = true
	}
	d.nalBuf = d.nalBuf[:0]
	d.fuOpen = false
}

func (d *Depacketizer) finish() *AccessUnit {
	au := d.cur
	if au == nil {
		return nil
	}
	au.Marker = true
	d.cur = nil
	if len(au.Data) == 0 {
		return nil
	}
	return au
}

func (a *AccessUnit) add(p *rtpf.Packet, recv uint64) {
	a.RecvSeqs = append(a.RecvSeqs, recv)
	a.Packets++
	a.PayloadSize += len(p.Payload)
}

// Flush emits a pending unit at end of input.
func (d *Depacketizer) Flush() []*AccessUnit {
	if d.cur == nil {
		return nil
	}
	return []*AccessUnit{d.finish()}
}
