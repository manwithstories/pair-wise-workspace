// Package fanout turns normalized relay blocks into independently
// recoverable representation layers. Each layer has its own bit depth and
// XOR parity group; a lost packet in one layer is recovered from that layer's
// parity without touching the other layers.
package fanout

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"

	"relay/internal/fault"
	"relay/internal/wavio"
)

// Kind names a representation layer.
type Kind string

const (
	KindHigh Kind = "high"
	KindMid  Kind = "mid"
	KindLow  Kind = "low"
)

// Kinds returns the layer order used everywhere.
func Kinds() []Kind { return []Kind{KindHigh, KindMid, KindLow} }

// GroupSize is the number of data packets protected by one XOR parity packet.
const GroupSize = 4

// Packet is one wire unit of a representation layer.
type Packet struct {
	Seq        uint64
	Layer      Kind
	BitDepth   int
	RelayStart int64
	Frames     int
	Channels   int
	Group      uint64
	Index      int // position within the group, 0..GroupSize-1; -1 for parity
	IsParity   bool
	Payload    []byte
	// Lens records the payload length of each data packet in the group. It
	// is only set on parity packets and lets recovery restore an odd or
	// short payload exactly.
	Lens []int
}

// Len returns the payload length in bytes.
func (p Packet) Len() int { return len(p.Payload) }

// Hash is the 64-bit SHA-256 truncation used for segment evidence.
func (p Packet) Hash() uint64 {
	sum := sha256.Sum256(p.Payload)
	return binary.BigEndian.Uint64(sum[:8])
}

// Encoder is a per-layer packetizer. Frames are grouped in GroupSize
// packets; every group ends with one XOR parity packet covering the data
// packets' payloads.
type Encoder struct {
	kind  Kind
	bits  int
	next  int64 // next relay frame
	seq   uint64
	group uint64
	datas []Packet // pending data packets in the open group
}

// NewEncoder builds an encoder for one layer. bitDepth must be 16, 24 or 32.
func NewEncoder(kind Kind, bitDepth int) (*Encoder, error) {
	switch bitDepth {
	case 16, 24, 32:
	default:
		return nil, fault.New(fault.ClassUsage, fault.CodeBitDepth, "fanout.new",
			fmt.Sprintf("layer %s bit depth %d outside 16/24/32", kind, bitDepth))
	}
	switch kind {
	case KindHigh, KindMid, KindLow:
	default:
		return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "fanout.new", "unknown layer "+string(kind))
	}
	return &Encoder{kind: kind, bits: bitDepth}, nil
}

// Kind returns the layer name.
func (e *Encoder) Kind() Kind { return e.kind }

// BitDepth returns the layer bit depth.
func (e *Encoder) BitDepth() int { return e.bits }

// Encode quantises and packetizes one relay block. Blocks must arrive in
// relay order without gaps.
func (e *Encoder) Encode(b wavio.Block) ([]Packet, error) {
	if b.RelayStart != e.next {
		return nil, fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "fanout.encode",
			fmt.Sprintf("layer %s expects frame %d, got %d", e.kind, e.next, b.RelayStart)).WithFrame(b.RelayStart)
	}
	if b.Frames <= 0 || b.Channels < 1 || len(b.Samples) != b.Frames*b.Channels {
		return nil, fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "fanout.encode", "malformed block")
	}
	pkt := Packet{
		Seq:        e.seq,
		Layer:      e.kind,
		BitDepth:   e.bits,
		RelayStart: b.RelayStart,
		Frames:     b.Frames,
		Channels:   b.Channels,
		Group:      e.group,
		Index:      len(e.datas),
		Payload:    Quantize(b.Samples, e.bits),
	}
	e.seq++
	e.next += int64(b.Frames)
	e.datas = append(e.datas, pkt)
	out := []Packet{pkt}
	if len(e.datas) == GroupSize {
		out = append(out, e.parity())
	}
	return out, nil
}

// Close emits a final, partially filled parity group so trailing packets are
// still protected.
func (e *Encoder) Close() []Packet {
	if len(e.datas) == 0 {
		return nil
	}
	return []Packet{e.parity()}
}

func (e *Encoder) parity() Packet {
	lens := make([]int, len(e.datas))
	for i, p := range e.datas {
		lens[i] = len(p.Payload)
	}
	// A parity packet inherits the sequence number of the last data packet
	// it protects. Data sequence numbers stay dense (one per data packet),
	// so seq/GroupSize is exactly the group id; parity is never assigned the
	// next data sequence.
	lastPkt := e.datas[len(e.datas)-1]
	pkt := Packet{
		Seq:        lastPkt.Seq,
		Layer:      e.kind,
		BitDepth:   e.bits,
		RelayStart: lastPkt.RelayStart,
		Frames:     lastPkt.Frames,
		Channels:   lastPkt.Channels,
		Group:      e.group,
		Index:      -1,
		IsParity:   true,
		Payload:    xorAll(e.datas),
		Lens:       lens,
	}
	e.group++
	e.datas = e.datas[:0]
	return pkt
}

// Decoder holds the received packets of one layer until a group is complete
// enough to recover.
type Decoder struct {
	kind      Kind
	bits      int
	channels  int
	groups    map[uint64]*group
	parities  int
	recovered int
}

type group struct {
	data   map[uint64]Packet
	parity Packet
}

// NewDecoder builds a decoder for the layer's bit depth and channel count.
func NewDecoder(kind Kind, bitDepth, channels int) (*Decoder, error) {
	if _, err := NewEncoder(kind, bitDepth); err != nil {
		return nil, err
	}
	if channels < 1 || channels > 8 {
		return nil, fault.New(fault.ClassUsage, fault.CodeChannels, "fanin.new", "decoder channel count must be 1..8")
	}
	return &Decoder{kind: kind, bits: bitDepth, channels: channels, groups: map[uint64]*group{}}, nil
}

// Add inserts a packet. A duplicate sequence number is idempotent: the first
// copy wins and the call reports false without error.
func (d *Decoder) Add(p Packet) (bool, error) {
	if p.Layer != d.kind {
		return false, fault.New(fault.ClassInvariant, fault.CodeInvalidArgument, "fanin.add",
			fmt.Sprintf("packet for %s routed to %s", p.Layer, d.kind))
	}
	if p.BitDepth != d.bits {
		return false, fault.New(fault.ClassInvariant, fault.CodeBitDepth, "fanin.add", "bit depth mismatch")
	}
	if p.IsParity {
		g := d.group(p.Seq / GroupSize)
		if g.parity.Payload != nil {
			// Conflicting parity is a link fault, identical retransmission is
			// a harmless duplicate.
			if g.parity.Seq != p.Seq || !eqBytes(g.parity.Payload, p.Payload) {
				return false, fault.New(fault.ClassInvariant, fault.CodeRecoveryFailed, "fanin.add", "conflicting parity for group")
			}
			return false, nil
		}
		g.parity = p
		d.parities++
		return true, nil
	}
	// Packets are grouped by sequence number modulo GroupSize, not by the
	// Group field, so a group stays intact even when a caller overlaps two
	// encoders' sequence spaces; recovery can then always size the group.
	g := d.group(p.Seq / GroupSize)
	if _, ok := g.data[p.Seq]; ok {
		return false, nil
	}
	g.data[p.Seq] = p
	return true, nil
}

func (d *Decoder) group(id uint64) *group {
	g := d.groups[id]
	if g == nil {
		g = &group{data: map[uint64]Packet{}}
		d.groups[id] = g
	}
	return g
}

// Recover returns the data packets of a group in sequence order. When exactly
// one data packet is missing, both of its neighbours arrived and the parity
// is present, it is reconstructed; the second return value reports which
// packet, if any, was recovered. Packets that did arrive are always returned,
// including when a group cannot be repaired.
func (d *Decoder) Recover(g uint64) ([]Packet, *Packet, error) {
	grp := d.groups[g]
	if grp == nil {
		return nil, nil, nil
	}
	if len(grp.data) == GroupSize || grp.parity.Payload == nil || len(grp.data) == 0 {
		return sorted(grp.data), nil, nil
	}
	// The group's real size is the number of data packets the parity was
	// built from; the final group may hold fewer than GroupSize packets.
	if len(grp.parity.Lens) == 0 {
		return sorted(grp.data), nil, nil
	}
	n := len(grp.parity.Lens)
	indices := map[int]bool{}
	for _, p := range grp.data {
		if p.Index >= 0 && p.Index < n {
			indices[p.Index] = true
		}
	}
	var missing []int
	for i := 0; i < n; i++ {
		if !indices[i] {
			missing = append(missing, i)
		}
	}
	// A complete group needs nothing, and without both neighbours there is
	// no anchor for a missing interval; either way the gap policy decides.
	if len(missing) == 0 || len(missing) > 1 ||
		(missing[0] == 0 && !indices[n-1]) || (missing[0] == n-1 && !indices[0]) {
		return sorted(grp.data), nil, nil
	}
	idx := missing[0]
	want := grp.parity.Lens[idx]
	restored := append([]byte(nil), grp.parity.Payload[:want]...)
	var prev, next *Packet
	for i := range grp.data {
		p := grp.data[i]
		for j := range p.Payload {
			if j < want {
				restored[j] ^= p.Payload[j]
			}
		}
		if p.Index < idx && (prev == nil || p.Index > prev.Index) {
			c := p
			prev = &c
		}
		if p.Index > idx && (next == nil || p.Index < next.Index) {
			c := p
			next = &c
		}
	}
	template := prev
	if template == nil {
		template = next
	}
	bytesPer := d.bits / 8
	if template == nil || want%(bytesPer*template.Channels) != 0 {
		return nil, nil, fault.New(fault.ClassInvariant, fault.CodeRecoveryFailed, "fanin.recover",
			"recovered payload is not sample aligned")
	}
	frames := want / (bytesPer * template.Channels)
	var start int64
	switch {
	case prev != nil:
		start = prev.RelayStart + int64(prev.Frames)
	case next != nil:
		start = next.RelayStart - int64(frames)
	}
	missingSeq := uint64(0)
	if next != nil {
		missingSeq = next.Seq - uint64(next.Index-idx)
	} else {
		missingSeq = prev.Seq + uint64(idx-prev.Index)
	}
	rec := Packet{
		Seq:        missingSeq,
		Layer:      d.kind,
		BitDepth:   d.bits,
		RelayStart: start,
		Frames:     frames,
		Channels:   template.Channels,
		Group:      missingSeq / GroupSize,
		Index:      idx,
		Payload:    restored,
	}
	grp.data[missingSeq] = rec
	d.recovered++
	return sorted(grp.data), &rec, nil
}

// Decode converts data packets back to normalized blocks in order.
func (d *Decoder) Decode(pkts []Packet) ([]wavio.Block, error) {
	var out []wavio.Block
	bytesPer := d.bits / 8
	for _, p := range pkts {
		if p.IsParity {
			continue
		}
		if len(p.Payload)%bytesPer != 0 || len(p.Payload) == 0 {
			return nil, fault.New(fault.ClassInvariant, fault.CodeRecoveryFailed, "fanin.decode",
				"payload not sample aligned").WithFrame(p.RelayStart)
		}
		ch := p.Channels
		if ch != d.channels {
			return nil, fault.New(fault.ClassInvariant, fault.CodeChannels, "fanin.decode", "channel count mismatch")
		}
		samples := Dequantize(p.Payload, d.bits)
		frames := len(samples) / ch
		out = append(out, wavio.Block{
			StartFrame: p.RelayStart, RelayStart: p.RelayStart,
			Frames: frames, Channels: ch, Samples: samples,
		})
	}
	return out, nil
}

// Recovered reports how many packets this decoder reconstructed.
func (d *Decoder) Recovered() int { return d.recovered }

// Parities reports how many parity packets were accepted.
func (d *Decoder) Parities() int { return d.parities }

func sorted(m map[uint64]Packet) []Packet {
	out := make([]Packet, 0, len(m))
	for _, p := range m {
		out = append(out, p)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Seq < out[j-1].Seq; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func xorAll(datas []Packet) []byte {
	maxLen := 0
	for _, d := range datas {
		if len(d.Payload) > maxLen {
			maxLen = len(d.Payload)
		}
	}
	out := make([]byte, maxLen)
	for _, d := range datas {
		for i := range d.Payload {
			out[i] ^= d.Payload[i]
		}
	}
	return out
}

func eqBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Quantize converts normalized samples to interleaved integer PCM bytes,
// clamping to the layer's full-scale range.
func Quantize(samples []float64, bits int) []byte {
	bytesPer := bits / 8
	out := make([]byte, len(samples)*bytesPer)
	max := int64(1)<<(bits-1) - 1
	min := -max - 1
	for i, v := range samples {
		q := int64(math.Round(v * float64(max+1)))
		if q > max {
			q = max
		}
		if q < min {
			q = min
		}
		u := uint32(int32(q))
		for b := 0; b < bytesPer; b++ {
			out[i*bytesPer+b] = byte(u >> (8 * b))
		}
	}
	return out
}

// Dequantize converts interleaved integer PCM bytes back to normalized
// samples.
func Dequantize(payload []byte, bits int) []float64 {
	bytesPer := bits / 8
	n := len(payload) / bytesPer
	out := make([]float64, n)
	scale := 1 / float64(int64(1)<<uint(bits-1))
	for i := 0; i < n; i++ {
		var u uint32
		for b := 0; b < bytesPer; b++ {
			u |= uint32(payload[i*bytesPer+b]) << (8 * b)
		}
		if bits < 32 && u&(1<<uint(bits-1)) != 0 {
			u |= ^uint32((1 << uint(bits)) - 1) // sign-extend to 32 bits
		}
		out[i] = float64(int32(u)) * scale
	}
	return out
}
