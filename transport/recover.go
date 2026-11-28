package transport

import (
	"sort"

	"github.com/clearliu/archivectl/clock"
)

// Receiver reassembles one rendition's damaged packet stream. It is
// per-layer independent: every rendition owns its own Receiver so recovery
// state never crosses bitrate boundaries.
type Receiver struct {
	groupSize int
	// seenSeq deduplicates retransmitted packets; a second copy is counted
	// but never re-applied, which keeps resume runs from double counting.
	seenSeq map[uint32]bool
	groups  map[uint32]*groupState
	order   []uint32

	RecoveredCount int
	DuplicateCount int
	ReorderedCount int
	// FirstFailure is the absolute sequence number where damage exceeded
	// the recovery budget, or -1.
	FirstFailure int64
	// FailedGroup is the verification group that could not be reconstructed.
	FailedGroup uint32
}

type groupState struct {
	data    [][]byte
	parity  [][]byte
	present []bool
	padLen  int
	have    int
}

// NewReceiver builds a receiver matching the sender's packetizer geometry.
func NewReceiver(groupSize int) *Receiver {
	if groupSize <= 0 {
		groupSize = 4
	}
	return &Receiver{
		groupSize:    groupSize,
		seenSeq:      map[uint32]bool{},
		groups:       map[uint32]*groupState{},
		FirstFailure: -1,
	}
}

// Ingest accepts one observed packet (possibly a duplicate or out of
// order). It returns nil on a harmless duplicate and only errors when a
// group becomes provably unrecoverable.
func (rc *Receiver) Ingest(p *Packet) error {
	if rc.seenSeq[p.Seq] {
		rc.DuplicateCount++
		return nil
	}
	rc.seenSeq[p.Seq] = true
	gs := rc.groups[p.Group]
	if gs == nil {
		gs = &groupState{
			data:    make([][]byte, rc.groupSize),
			parity:  make([][]byte, MaxRecoverableLoss),
			present: make([]bool, rc.groupSize),
		}
		rc.groups[p.Group] = gs
		rc.order = append(rc.order, p.Group)
	}
	switch p.Kind {
	case KindData:
		if int(p.Index) >= rc.groupSize {
			return clock.NewFault(clock.FaultInvalidInput, -1, "transport",
				"data index %d out of range %d", p.Index, rc.groupSize)
		}
		if !gs.present[p.Index] {
			gs.data[p.Index] = append([]byte(nil), p.Data...)
			gs.present[p.Index] = true
			gs.have++
		}
	case KindParity:
		if int(p.Index) < MaxRecoverableLoss {
			gs.parity[p.Index] = append([]byte(nil), p.Data...)
		}
	}
	return nil
}

// GroupResult is one reconstructed verification group.
type GroupResult struct {
	GroupID uint32
	Data    [][]byte
	PadLen  int
	// Recovered is how many data packets had to be reconstructed.
	Recovered int
}

// Finalize runs recovery over every group in group order. A recoverable
// group is reconstructed; an over-limit group latches the first failure
// sequence and returns a FaultUnrecoverable, leaving all earlier groups
// available for commit (the resume boundary).
func (rc *Receiver) Finalize() ([]*GroupResult, error) {
	sort.Slice(rc.order, func(i, j int) bool { return rc.order[i] < rc.order[j] })
	var results []*GroupResult
	for _, gid := range rc.order {
		gs := rc.groups[gid]
		missing := 0
		for _, ok := range gs.present {
			if !ok {
				missing++
			}
		}
		if missing == 0 {
			results = append(results, &GroupResult{
				GroupID: gid, Data: gs.data, PadLen: gs.padLen,
			})
			continue
		}
		if missing > MaxRecoverableLoss || !parityReady(gs.parity, missing) {
			rc.FirstFailure = rc.firstMissingSeq(gid, gs)
			rc.FailedGroup = gid
			return results, clock.NewFault(clock.FaultUnrecoverable, rc.FirstFailure, "transport",
				"group %d lost %d packets, budget is %d", gid, missing, MaxRecoverableLoss)
		}
		recovered, err := Recover(gs.data, gs.parity, gs.present)
		if err != nil {
			rc.FirstFailure = rc.firstMissingSeq(gid, gs)
			rc.FailedGroup = gid
			return results, err
		}
		rc.RecoveredCount += missing
		results = append(results, &GroupResult{
			GroupID: gid, Data: recovered, PadLen: gs.padLen, Recovered: missing,
		})
	}
	return results, nil
}

// Reassemble concatenates reconstructed groups back into segment bytes,
// stripping recorded padding from the final group.
func Reassemble(results []*GroupResult) []byte {
	var out []byte
	for i, g := range results {
		for _, d := range g.Data {
			out = append(out, d...)
		}
		if i == len(results)-1 && g.PadLen > 0 {
			out = out[:len(out)-g.PadLen]
		}
	}
	return out
}

// SetPadLen records the padding of the final group, supplied by the
// packetizer metadata. It creates the group state on demand so it is safe
// to call before any packets of that group have been ingested.
func (rc *Receiver) SetPadLen(group uint32, pad int) {
	gs := rc.groups[group]
	if gs == nil {
		gs = &groupState{
			data:    make([][]byte, rc.groupSize),
			parity:  make([][]byte, MaxRecoverableLoss),
			present: make([]bool, rc.groupSize),
		}
		rc.groups[group] = gs
		rc.order = append(rc.order, group)
	}
	gs.padLen = pad
}

func parityReady(parity [][]byte, missing int) bool {
	for i := 0; i < missing; i++ {
		if len(parity[i]) == 0 {
			return false
		}
	}
	return true
}

// firstMissingSeq returns the absolute sequence number of the first absent
// data packet in a group, giving the resume/failure anchor a stable,
// content-independent offset.
func (rc *Receiver) firstMissingSeq(gid uint32, gs *groupState) int64 {
	base := gid * uint32(rc.groupSize+MaxRecoverableLoss)
	for i, ok := range gs.present {
		if !ok {
			return int64(base + uint32(i))
		}
	}
	return int64(base)
}

// ReorderStats reports how often the observed stream arrived out of order;
// the injector feeds this back so the receiver can surface it.
func (rc *Receiver) ReorderStats() int { return rc.ReorderedCount }
