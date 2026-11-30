// Package rtp wraps Pion RTP parsing with extended sequence numbers,
// duplicate suppression and a unified error model shared across the
// recovery pipeline.
package rtp

import (
	"github.com/pion/rtp"
)

// ErrClass is the unified packet error classification used consistently
// by recovery, jitter buffer and timeline modules.
type ErrClass int

const (
	ErrNone ErrClass = iota
	ErrDuplicate
	ErrMissing
	ErrUnrecoverable
	ErrMalformed
	ErrLate
)

func (c ErrClass) String() string {
	switch c {
	case ErrNone:
		return "ok"
	case ErrDuplicate:
		return "duplicate"
	case ErrMissing:
		return "missing"
	case ErrUnrecoverable:
		return "unrecoverable"
	case ErrMalformed:
		return "malformed"
	case ErrLate:
		return "late"
	}
	return "unknown"
}

// Packet is a received RTP packet on the extended-sequence timeline.
type Packet struct {
	Pkt       *rtp.Packet
	ExtSeq    uint64
	ArrivalNs int64
	Class     ErrClass
	Reason    string
}

// Unmarshal parses a raw datagram via Pion. Malformed input is reported
// through the unified error model, never panics.
func Unmarshal(raw []byte, arrivalNs int64) *Packet {
	p := &rtp.Packet{}
	if err := p.Unmarshal(raw); err != nil {
		return &Packet{ArrivalNs: arrivalNs, Class: ErrMalformed, Reason: err.Error()}
	}
	return &Packet{Pkt: p, ArrivalNs: arrivalNs}
}

// Sequencer extends 16-bit RTP sequence numbers to a monotonic 64-bit
// domain, tolerating reordering within half the range.
type Sequencer struct {
	cycles  uint64
	maxSeq  uint16
	started bool
}

// Extend maps a wire sequence number into the extended domain.
func (s *Sequencer) Extend(seq uint16) uint64 {
	if !s.started {
		s.started = true
		s.maxSeq = seq
		return uint64(seq)
	}
	switch {
	case seq > s.maxSeq:
		if seq-s.maxSeq > 0x8000 {
			// late packet from the previous cycle; do not move state
			if s.cycles >= 1<<16 {
				return s.cycles - 1<<16 + uint64(seq)
			}
			return uint64(seq)
		}
		s.maxSeq = seq
	case seq < s.maxSeq:
		if s.maxSeq-seq > 0x8000 {
			s.cycles += 1 << 16 // forward wrap
			s.maxSeq = seq
		}
	}
	return s.cycles + uint64(seq)
}

// Deduper suppresses duplicate extended sequence numbers within a
// sliding window and counts them for injection statistics.
type Deduper struct {
	window     uint64
	bits       []uint64
	base       uint64
	started    bool
	Duplicates int
}

// NewDeduper creates a deduper tracking the last window sequence numbers.
func NewDeduper(window uint64) *Deduper {
	if window == 0 {
		window = 4096
	}
	return &Deduper{window: window, bits: make([]uint64, (window+63)/64)}
}

// Accept reports whether ext is new; duplicates are counted and rejected.
func (d *Deduper) Accept(ext uint64) bool {
	if !d.started {
		d.started = true
		d.base = ext
	}
	if ext < d.base {
		d.Duplicates++ // fell out of the window entirely
		return false
	}
	off := ext - d.base
	if off >= d.window {
		shift := off - d.window + 1
		d.shift(shift)
		off = d.window - 1
	}
	word, bit := off/64, uint(off%64)
	if d.bits[word]&(1<<bit) != 0 {
		d.Duplicates++
		return false
	}
	d.bits[word] |= 1 << bit
	return true
}

func (d *Deduper) shift(n uint64) {
	words := n / 64
	rem := uint(n % 64)
	if words >= uint64(len(d.bits)) {
		for i := range d.bits {
			d.bits[i] = 0
		}
	} else {
		copy(d.bits, d.bits[words:])
		for i := len(d.bits) - int(words); i < len(d.bits); i++ {
			d.bits[i] = 0
		}
	}
	if rem > 0 {
		for i := 0; i < len(d.bits)-1; i++ {
			d.bits[i] = d.bits[i]>>rem | d.bits[i+1]<<(64-rem)
		}
		d.bits[len(d.bits)-1] >>= rem
	}
	d.base += n
}
