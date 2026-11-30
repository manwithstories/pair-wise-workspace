package rtpf

import (
	"fmt"
	"sort"

	"archivectl/internal/model"
)

// Reorderer emits RTP records in sequence order using a bounded window. Records
// that arrive after the window has passed are reported as late, duplicates are
// collapsed and gaps are reported as dropped packets with the original receive
// sequence of the first record that exposed the gap.
type Reorderer struct {
	window    int
	next      uint16
	started   bool
	buf       map[uint16]*Record
	emitted   map[uint16]bool
	emittedN  int
	faults    *model.FaultLog
	lastRecv  uint64
	maxSeen   uint16
	haveMax   bool
	reordered int
}

// NewReorderer builds a reorder buffer. Window is clamped to [1,64].
func NewReorderer(window int, faults *model.FaultLog) *Reorderer {
	if window < 1 {
		window = 1
	}
	if window > 64 {
		window = 64
	}
	return &Reorderer{
		window:  window,
		buf:     map[uint16]*Record{},
		emitted: map[uint16]bool{},
		faults:  faults,
	}
}

// Push adds an RTP record and returns any records now safe to emit.
func (r *Reorderer) Push(rec *Record) []*Record {
	if rec == nil || rec.Packet == nil || rec.Packet.Kind != KindRTP {
		return nil
	}
	seq := rec.Packet.Seq
	r.lastRecv = rec.RecvSeq
	if !r.started {
		r.started = true
		r.next = seq
	}
	if r.haveMax && int16(seq-r.maxSeen) < 0 && !r.emitted[seq] {
		r.reordered++
	}
	if !r.haveMax || int16(seq-r.maxSeen) > 0 {
		r.maxSeen = seq
		r.haveMax = true
	}
	if r.emitted[seq] {
		f := model.NewFault(model.ClassDuplicatePacket, &rec.RecvSeq, fmt.Sprintf("duplicate rtp seq %d", seq))
		r.faults.Add(f)
		return nil
	}
	if d := int16(seq - r.next); d < 0 {
		f := model.NewFault(model.ClassLatePacket, &rec.RecvSeq, fmt.Sprintf("late rtp seq %d (expected %d)", seq, r.next))
		r.faults.Add(f)
		return nil
	}
	if _, ok := r.buf[seq]; ok {
		f := model.NewFault(model.ClassDuplicatePacket, &rec.RecvSeq, fmt.Sprintf("duplicate rtp seq %d", seq))
		r.faults.Add(f)
		return nil
	}
	r.buf[seq] = rec
	var out []*Record
	out = append(out, r.drain()...)
	for len(r.buf) > r.window {
		out = append(out, r.advanceGap()...)
	}
	return out
}

// Flush emits everything still buffered; gaps before the highest buffered
// sequence are reported as dropped.
func (r *Reorderer) Flush() []*Record {
	var out []*Record
	out = append(out, r.drain()...)
	for len(r.buf) > 0 {
		out = append(out, r.advanceGap()...)
		out = append(out, r.drain()...)
	}
	return out
}

func (r *Reorderer) markEmitted(seq uint16) {
	r.emitted[seq] = true
	r.emittedN++
	if r.emittedN > 8192 {
		// Drop the oldest half of the ring cheaply by rebuilding.
		for k := range r.emitted {
			if int16(k-r.next) < -4096 {
				delete(r.emitted, k)
			}
		}
		r.emittedN = len(r.emitted)
	}
}

func (r *Reorderer) drain() []*Record {
	var out []*Record
	for {
		rec, ok := r.buf[r.next]
		if !ok {
			return out
		}
		delete(r.buf, r.next)
		r.markEmitted(r.next)
		r.next++
		out = append(out, rec)
	}
}

func (r *Reorderer) advanceGap() []*Record {
	keys := make([]int, 0, len(r.buf))
	for s := range r.buf {
		keys = append(keys, int(s))
	}
	sort.Ints(keys)
	if len(keys) == 0 {
		return nil
	}
	lo := uint16(keys[0])
	// Distance from next to lo in sequence space; treat > 32767 as behind.
	gap := int16(lo - r.next)
	if gap <= 0 {
		// Buffered sequence is behind next: it is late, discard and report.
		rec := r.buf[lo]
		delete(r.buf, lo)
		f := model.NewFault(model.ClassLatePacket, &rec.RecvSeq, fmt.Sprintf("late rtp seq %d", lo))
		r.faults.Add(f)
		return nil
	}
	recv := r.lastRecv
	for s := r.next; s != lo; s++ {
		f := model.NewFault(model.ClassDroppedPacket, &recv, fmt.Sprintf("missing rtp seq %d", s))
		r.faults.Add(f)
	}
	r.next = lo
	return r.drain()
}

// Window returns the configured window size.
func (r *Reorderer) Window() int { return r.window }

// Reordered returns the number of packets that arrived out of sequence order.
func (r *Reorderer) Reordered() int { return r.reordered }
