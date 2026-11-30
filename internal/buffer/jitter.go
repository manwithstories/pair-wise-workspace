// Package buffer implements an adaptive jitter buffer keyed on extended
// sequence numbers. Late packets never flow back into committed chunks;
// capacity drops always record their reason.
package buffer

import (
	"sort"

	"archiver/internal/rtp"
)

// DropReason explains why a packet left the buffer without being committed.
type DropReason string

const (
	DropLate       DropReason = "late_after_commit"
	DropCapacity   DropReason = "capacity_exceeded"
	DropDuplicate  DropReason = "duplicate"
	DropUnplayable DropReason = "unplayable"
)

// Drop records a discarded packet and its reason.
type Drop struct {
	ExtSeq uint64
	Reason DropReason
}

// Buffer reorders packets by extended sequence number and releases them
// after an adaptively estimated delay.
type Buffer struct {
	capacity  int
	frameNs   int64 // nominal inter-packet interval of the stream
	minDelay  int64
	maxDelay  int64
	jitter    int64 // RFC 3550-style smoothed jitter estimate
	target    int64 // current adaptive playout delay
	pending   map[uint64]*rtp.Packet
	committed uint64 // highest extended seq ever released
	hasCommit bool
	baseSeq   uint64 // first seq seen, anchors the playout schedule
	baseArr   int64  // arrival time of the anchor packet
	prevTrans int64
	started   bool
	Drops     []Drop
}

// New creates a buffer; frameNs is the stream's nominal packet interval,
// delay bounds clamp the adaptive target.
func New(capacity int, frameNs, minDelay, maxDelay int64) *Buffer {
	if capacity <= 0 {
		capacity = 512
	}
	return &Buffer{
		capacity: capacity,
		frameNs:  frameNs,
		minDelay: minDelay,
		maxDelay: maxDelay,
		target:   minDelay,
		pending:  make(map[uint64]*rtp.Packet),
	}
}

// TargetDelay returns the current adaptive playout delay in ns.
func (b *Buffer) TargetDelay() int64 { return b.target }

// Jitter returns the smoothed jitter estimate in ns.
func (b *Buffer) Jitter() int64 { return b.jitter }

// Len returns the number of buffered packets.
func (b *Buffer) Len() int { return len(b.pending) }

// Push inserts a packet. It returns false when the packet is dropped;
// every drop is recorded with its reason.
func (b *Buffer) Push(p *rtp.Packet) bool {
	if b.hasCommit && p.ExtSeq <= b.committed {
		b.Drops = append(b.Drops, Drop{p.ExtSeq, DropLate})
		return false
	}
	if _, exists := b.pending[p.ExtSeq]; exists {
		b.Drops = append(b.Drops, Drop{p.ExtSeq, DropDuplicate})
		return false
	}
	if !b.started {
		b.started = true
		b.baseSeq = p.ExtSeq
		b.baseArr = p.ArrivalNs
		b.prevTrans = 0
	} else {
		b.updateJitter(p)
	}
	if len(b.pending) >= b.capacity {
		// Evict the most overdue (lowest seq) pending packet to make room.
		lowest := uint64(0)
		first := true
		for s := range b.pending {
			if first || s < lowest {
				lowest, first = s, false
			}
		}
		delete(b.pending, lowest)
		b.Drops = append(b.Drops, Drop{lowest, DropCapacity})
	}
	b.pending[p.ExtSeq] = p
	return true
}

// updateJitter applies the RFC 3550 interarrival jitter estimator on the
// transit time (arrival minus ideal schedule position).
func (b *Buffer) updateJitter(p *rtp.Packet) {
	transit := p.ArrivalNs - b.baseArr - int64(p.ExtSeq-b.baseSeq)*b.frameNs
	d := transit - b.prevTrans
	if d < 0 {
		d = -d
	}
	b.jitter += (d - b.jitter) / 16
	b.prevTrans = transit
	// Adaptive target: base minimum plus two jitter sigmas, clamped.
	t := b.minDelay + 2*b.jitter
	if t > b.maxDelay {
		t = b.maxDelay
	}
	if t < b.minDelay {
		t = b.minDelay
	}
	b.target = t
}

// deadline computes a packet's playout time on the simulated clock.
func (b *Buffer) deadline(extSeq uint64) int64 {
	return b.baseArr + int64(extSeq-b.baseSeq)*b.frameNs + b.target
}

// DeadlineOf returns the current playout deadline estimate for extSeq,
// allowing callers to measure playout latency at release time.
func (b *Buffer) DeadlineOf(extSeq uint64) int64 { return b.deadline(extSeq) }

// Due releases all packets whose playout deadline has passed, in
// extended-sequence order. Released packets are committed: nothing older
// will ever be accepted again.
func (b *Buffer) Due(now int64) []*rtp.Packet {
	var due []uint64
	for s := range b.pending {
		if b.deadline(s) <= now {
			due = append(due, s)
		}
	}
	sort.Slice(due, func(i, j int) bool { return due[i] < due[j] })
	out := make([]*rtp.Packet, 0, len(due))
	for _, s := range due {
		out = append(out, b.pending[s])
		delete(b.pending, s)
		if !b.hasCommit || s > b.committed {
			b.committed = s
			b.hasCommit = true
		}
	}
	return out
}

// Flush releases every pending packet in sequence order (end of stream).
func (b *Buffer) Flush() []*rtp.Packet {
	var seqs []uint64
	for s := range b.pending {
		seqs = append(seqs, s)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	out := make([]*rtp.Packet, 0, len(seqs))
	for _, s := range seqs {
		out = append(out, b.pending[s])
		delete(b.pending, s)
		if !b.hasCommit || s > b.committed {
			b.committed = s
			b.hasCommit = true
		}
	}
	return out
}
