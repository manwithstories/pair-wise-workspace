// Package recovery implements single-parity XOR FEC. Each group of N media
// packets carries one parity packet that can rebuild exactly one missing
// member. Groups with more than one missing member are reported as
// unrecoverable and their time holes are preserved. Packets that arrived
// intact are never modified: the parity path only fills gaps, it never
// overwrites original payloads or timestamps.
package recovery

import (
	"encoding/binary"

	"fieldpost/internal/timeline"
)

// ParityHeaderLen is baseSeq(2) + count(1).
const ParityHeaderLen = 3

// BuildParity encodes the parity packet payload for one group. payloads are
// the group's media payloads in sequence order. The encoded form is:
//
//	baseSeq uint16 | count uint8 | count x uint16 lengths | XOR body
//
// where the XOR body is the bytewise XOR of all payloads zero-padded to the
// longest member.
func BuildParity(baseSeq uint16, payloads [][]byte) []byte {
	max := 0
	for _, p := range payloads {
		if len(p) > max {
			max = len(p)
		}
	}
	out := make([]byte, ParityHeaderLen+2*len(payloads), ParityHeaderLen+2*len(payloads)+max)
	binary.LittleEndian.PutUint16(out[0:2], baseSeq)
	out[2] = byte(len(payloads))
	for i, p := range payloads {
		binary.LittleEndian.PutUint16(out[ParityHeaderLen+2*i:], uint16(len(p)))
	}
	body := make([]byte, max)
	for _, p := range payloads {
		for i, b := range p {
			body[i] ^= b
		}
	}
	return append(out, body...)
}

// GroupResult reports the outcome for one FEC group.
type GroupResult struct {
	// Payloads[i] is the payload for extended sequence Start+i, or nil for
	// an unrecoverable hole.
	Payloads [][]byte
	// Recovered lists group indices rebuilt from parity.
	Recovered []int
	// Unrecoverable lists group indices that remain holes.
	Unrecoverable []int
}

// RecoverGroup reconstructs one group of count members. startExt is the
// extended sequence of member 0; got maps extended sequence to payload for
// members that arrived. parity is the group's parity packet payload and may
// be nil if the parity packet itself was lost.
func RecoverGroup(startExt int64, count int, parity []byte, got map[int64][]byte) GroupResult {
	res := GroupResult{Payloads: make([][]byte, count)}
	var missing []int
	lens := make([]int, count)
	max := 0
	haveParity := len(parity) >= ParityHeaderLen+2*count && int(parity[2]) == count
	if haveParity {
		for i := 0; i < count; i++ {
			lens[i] = int(binary.LittleEndian.Uint16(parity[ParityHeaderLen+2*i:]))
			if lens[i] > max {
				max = lens[i]
			}
		}
		if len(parity) < ParityHeaderLen+2*count+max {
			haveParity = false
		}
	}
	for i := 0; i < count; i++ {
		if p, ok := got[startExt+int64(i)]; ok {
			// Original packets are kept verbatim, never overwritten.
			res.Payloads[i] = p
			if !haveParity {
				lens[i] = len(p)
			}
		} else {
			missing = append(missing, i)
		}
	}
	if len(missing) == 0 || !haveParity {
		if !haveParity {
			res.Unrecoverable = missing
		}
		return res
	}
	body := parity[ParityHeaderLen+2*count:]
	switch len(missing) {
	case 1:
		m := missing[0]
		acc := append([]byte(nil), body[:max]...)
		for i := 0; i < count; i++ {
			if i == m {
				continue
			}
			for j, b := range res.Payloads[i] {
				acc[j] ^= b
			}
		}
		res.Payloads[m] = acc[:lens[m]]
		res.Recovered = []int{m}
	default:
		// More than one hole: parity cannot help. Keep the holes.
		res.Unrecoverable = missing
	}
	return res
}

// Err is the package-level unrecoverable-loss marker, aliased from the
// unified error model so callers have one errors.Is target.
var Err = timeline.ErrUnrecoverable
