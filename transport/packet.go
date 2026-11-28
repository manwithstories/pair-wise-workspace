// Package transport models the return-link packet layer that sits between
// each rendition and the fan-in boundary check. It packetizes recovered
// segment bytes into an ordered sequence, injects seeded link damage
// (duplicates, reordering, burst loss, bandwidth drift) and recovers up to
// two missing packets per verification group using GF(256) parity.
package transport

import (
	"crypto/sha256"
)

// MaxRecoverableLoss is the per-group recovery budget promised by the
// archive contract: at most two missing packets in one verification
// group can be reconstructed.
const MaxRecoverableLoss = 2

// DefaultPacketSize is the fixed payload width of one data packet.
const DefaultPacketSize = 1024

// Packet is one numbered unit on the virtual return link. Seq is unique
// and gap-free within a group; Kind distinguishes data from parity.
type Packet struct {
	Group uint32
	Seq   uint32
	Kind  PacketKind
	Data  []byte
	// Index is the position inside its group (data index or parity index).
	Index uint8
}

// PacketKind marks a packet as source data or erasure-coded parity.
type PacketKind uint8

const (
	KindData PacketKind = iota
	KindParity
)

// VerificationGroup bundles k data packets with MaxRecoverableLoss parity
// packets. The last data packet may be padded; PadLen records how many
// trailing zero bytes were added so recovery can strip them.
type VerificationGroup struct {
	GroupID uint32
	Data    [][]byte
	Parity  [][]byte
	PadLen  int
}

// Packetizer turns a byte stream into fixed-size data packets grouped
// into verification groups. It is streaming: callers push chunks and pull
// completed groups, so memory is bounded by group size, not segment size.
type Packetizer struct {
	packetSize int
	groupSize  int
	groupID    uint32
	buf        []byte
}

// NewPacketizer builds a packetizer. groupSize is the number of data
// packets per verification group; packetSize is the fixed payload width.
func NewPacketizer(packetSize, groupSize int) *Packetizer {
	if packetSize <= 0 {
		packetSize = DefaultPacketSize
	}
	if groupSize <= 0 {
		groupSize = 4
	}
	return &Packetizer{packetSize: packetSize, groupSize: groupSize}
}

// Push accepts source bytes and emits every verification group that can be
// completed. The final, partial group is withheld until Flush.
func (p *Packetizer) Push(chunk []byte) ([]*VerificationGroup, error) {
	p.buf = append(p.buf, chunk...)
	var groups []*VerificationGroup
	groupBytes := p.packetSize * p.groupSize
	for len(p.buf) >= groupBytes {
		g, err := p.buildGroup(p.buf[:groupBytes], 0)
		if err != nil {
			return nil, err
		}
		groups = append(groups, g)
		p.buf = p.buf[groupBytes:]
		p.groupID++
	}
	return groups, nil
}

// Flush emits the final partial group, padding the last packet to the
// fixed width and recording the pad length for the receiver.
func (p *Packetizer) Flush() (*VerificationGroup, error) {
	if len(p.buf) == 0 {
		return nil, nil
	}
	groupBytes := p.packetSize * p.groupSize
	pad := 0
	if len(p.buf) < groupBytes {
		pad = groupBytes - len(p.buf)
	}
	full := make([]byte, groupBytes)
	copy(full, p.buf)
	g, err := p.buildGroup(full, pad)
	if err != nil {
		return nil, err
	}
	p.buf = nil
	p.groupID++
	return g, nil
}

func (p *Packetizer) buildGroup(block []byte, pad int) (*VerificationGroup, error) {
	g := &VerificationGroup{GroupID: p.groupID, PadLen: pad}
	g.Data = make([][]byte, p.groupSize)
	for i := 0; i < p.groupSize; i++ {
		g.Data[i] = make([]byte, p.packetSize)
		copy(g.Data[i], block[i*p.packetSize:(i+1)*p.packetSize])
	}
	parity, err := EncodeParity(g.Data, MaxRecoverableLoss)
	if err != nil {
		return nil, err
	}
	g.Parity = parity
	return g, nil
}

// Flatten serializes a group into its on-link packet sequence (data then
// parity) with globally ordered sequence numbers derived from group id.
func Flatten(g *VerificationGroup) []*Packet {
	out := make([]*Packet, 0, len(g.Data)+len(g.Parity))
	base := g.GroupID * uint32(len(g.Data)+MaxRecoverableLoss)
	for i, d := range g.Data {
		out = append(out, &Packet{
			Group: g.GroupID, Seq: base + uint32(i),
			Kind: KindData, Index: uint8(i), Data: append([]byte(nil), d...),
		})
	}
	for i, q := range g.Parity {
		out = append(out, &Packet{
			Group: g.GroupID, Seq: base + uint32(len(g.Data)) + uint32(i),
			Kind: KindParity, Index: uint8(i), Data: append([]byte(nil), q...),
		})
	}
	return out
}

// GroupHash computes a deterministic SHA-256 over the canonical data bytes
// of a group (padding stripped), used to verify recovered content.
func GroupHash(g *VerificationGroup) [32]byte {
	total := len(g.Data) * len(g.Data[0])
	raw := make([]byte, 0, total)
	for _, d := range g.Data {
		raw = append(raw, d...)
	}
	return sha256.Sum256(raw[:total-g.PadLen])
}
