package ingest

import (
	"fmt"

	"bcast/internal/fault"
)

// RepairStore looks up the payload of a lost packet by its wire sequence
// number. It is backed by the local repair record written alongside a trace.
type RepairStore interface {
	Lookup(seq uint16) (payload []byte, ok bool)
}

// Stats summarizes jitter-buffer processing for one trace.
type Stats struct {
	Received   int // accepted, in-order or buffered packets
	Duplicates int // packets seen more than once
	Reordered  int // packets that arrived behind a newer packet
	Late       int // packets outside the bounded window
	Lost       int // packets declared lost and unrecoverable
	Repaired   int // lost packets recovered from the repair record
	Wraps      int // sequence-number wraparounds observed
}

// Buffer is a bounded jitter buffer: it deduplicates and reorders packets by
// extended sequence number, detects wraparound and SSRC conflicts, declares
// losses past a maximum gap and repairs them from a RepairStore.
type Buffer struct {
	window int // max packets held ahead of the delivery point
	maxGap int // forward jump that forces loss declaration
	repair RepairStore

	started bool
	ssrc    uint32
	next    uint32 // next extended sequence number to deliver
	maxExt  uint32 // highest extended sequence number seen
	pend    map[uint32]Packet
	lost    map[uint32]bool // recently declared-lost, bounded to window
	stats   Stats
}

func NewBuffer(window, maxGap int, repair RepairStore) *Buffer {
	if window < 1 {
		window = 1
	}
	if maxGap < 1 {
		maxGap = 1
	}
	return &Buffer{
		window: window, maxGap: maxGap, repair: repair,
		pend: make(map[uint32]Packet), lost: make(map[uint32]bool),
	}
}

func (b *Buffer) Stats() Stats { return b.stats }

// Checkpoint returns the next undelivered extended sequence number so an
// interrupted run can report a precise breakpoint.
func (b *Buffer) Checkpoint() uint32 { return b.next }

// extend maps a wire sequence number to the 32-bit extended space, tracking
// wraparound relative to the highest sequence number seen so far.
func (b *Buffer) extend(seq uint16) uint32 {
	ext := (b.maxExt & 0xffff0000) | uint32(seq)
	switch {
	case ext+0x8000 < b.maxExt:
		ext += 0x10000 // sequence wrapped forward past 0xffff
		b.stats.Wraps++
	case ext > b.maxExt+0x8000:
		ext -= 0x10000 // straggler from the previous cycle
	}
	return ext
}

// Push ingests one packet. SSRC changes mid-stream are rejected.
func (b *Buffer) Push(p Packet) error {
	if !b.started {
		b.started, b.ssrc = true, p.SSRC
		b.next, b.maxExt = uint32(p.Seq), uint32(p.Seq)
		b.pend[b.next] = p
		b.stats.Received++
		return nil
	}
	if p.SSRC != b.ssrc {
		return fault.New(fault.KindSSRCConflict, "ingest", -1, int64(p.Seq),
			fmt.Sprintf("ssrc changed from %#x to %#x", b.ssrc, p.SSRC))
	}
	ext := b.extend(p.Seq)
	switch {
	case ext < b.next:
		if b.lost[ext] {
			delete(b.lost, ext)
			b.stats.Late++ // arrived after loss was declared
		} else {
			b.stats.Duplicates++ // already delivered
		}
		return nil
	case ext-b.next >= uint32(b.window):
		b.stats.Late++ // beyond the bounded window
		return nil
	}
	if _, ok := b.pend[ext]; ok {
		b.stats.Duplicates++
		return nil
	}
	if ext < b.maxExt {
		b.stats.Reordered++
	}
	if ext > b.maxExt {
		b.maxExt = ext
	}
	b.pend[ext] = p
	b.stats.Received++
	return nil
}

// Pop returns the next in-order payload. A gap smaller than maxGap yields
// (nil, nil) so the caller can feed more packets; a gap at or beyond maxGap
// is repaired from the repair record or reported as an unrecoverable loss.
func (b *Buffer) Pop() ([]byte, error) {
	for {
		if p, ok := b.pend[b.next]; ok {
			delete(b.pend, b.next)
			b.next++
			return p.Payload, nil
		}
		if int64(b.maxExt)-int64(b.next) < int64(b.maxGap) {
			return nil, nil // wait for more packets
		}
		if b.repair != nil {
			if payload, ok := b.repair.Lookup(uint16(b.next)); ok {
				b.stats.Repaired++
				b.next++
				return payload, nil
			}
		}
		b.lost[b.next] = true
		b.stats.Lost++
		seq := b.next
		b.next++
		return nil, fault.New(fault.KindLoss, "ingest", -1, int64(uint16(seq)),
			fmt.Sprintf("unrecoverable gap at extended seq %d (checkpoint=%d)", seq, b.next))
	}
}

// Flush drains the buffer at end of trace, repairing or declaring losses for
// every remaining gap, and returns the remaining in-order payloads.
func (b *Buffer) Flush() ([][]byte, error) {
	var out [][]byte
	for b.next <= b.maxExt && b.started {
		if p, ok := b.pend[b.next]; ok {
			delete(b.pend, b.next)
			b.next++
			out = append(out, p.Payload)
			continue
		}
		if b.repair != nil {
			if payload, ok := b.repair.Lookup(uint16(b.next)); ok {
				b.stats.Repaired++
				b.next++
				out = append(out, payload)
				continue
			}
		}
		b.lost[b.next] = true
		b.stats.Lost++
		seq := b.next
		b.next++
		return out, fault.New(fault.KindLoss, "ingest", -1, int64(uint16(seq)),
			fmt.Sprintf("unrecoverable gap at extended seq %d (checkpoint=%d)", seq, b.next))
	}
	// Trim the lost-set bookkeeping bound.
	if len(b.lost) > b.window {
		b.lost = make(map[uint32]bool)
	}
	return out, nil
}
