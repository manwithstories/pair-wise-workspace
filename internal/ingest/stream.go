package ingest

import (
	"encoding/binary"
	"fmt"
	"sort"
)

// Packet is one transport packet with its continuity-derived sequence number.
type Packet struct {
	PID uint16
	Seq uint32
	CC  uint8
	Raw []byte // full 188-byte packet including the sync byte
}

// Stream is a scanned transport stream.
type Stream struct {
	Control    []Packet // PAT/PMT/null packets in arrival order
	Packets    []Packet // elementary packets in arrival order
	ByPID      map[uint16][]Packet
	Duplicates int
	BadTail    int // trailing bytes shorter than a packet
	// Reordered counts packets whose continuity counter stepped one slot
	// backwards before the following in-order packet; they are re-inserted in
	// order so reordering is pathological but not loss.
	Reordered int
}

// Scan splits a transport stream into packets and assigns each elementary
// packet a sequence number derived from its continuity counter. A gap in the
// continuity counter advances the sequence by the number of missing packets,
// so sequence numbers stay comparable with the retransmission log even when
// the primary capture lost packets.
//
// A single packet swapped with its neighbour is detected from the backward
// continuity step and moved back into order, so reordering is repaired
// rather than reported as loss.
func Scan(ts []byte) (*Stream, error) {
	s := &Stream{ByPID: map[uint16][]Packet{}}
	type pidState struct {
		seq uint32
		cc  uint8
		// pending holds a reordered packet until the following in-order
		// packet identifies its slot.
		pending   *[]byte
		pendingCC uint8
		lastEmit  int // index into s.Packets of the most recent packet
		lastSeq   uint32
	}
	state := map[uint16]*pidState{}
	s.BadTail = len(ts) % 188

	// emit appends a packet and keeps the by-PID index in step.
	emit := func(p Packet) int {
		s.Packets = append(s.Packets, p)
		s.ByPID[p.PID] = append(s.ByPID[p.PID], p)
		return len(s.Packets) - 1
	}
	// insertAt places a packet at index i in arrival order and keeps the
	// by-PID index ordered by sequence.
	insertAt := func(i int, p Packet) {
		s.Packets = append(s.Packets, Packet{})
		copy(s.Packets[i+1:], s.Packets[i:])
		s.Packets[i] = p
		list := s.ByPID[p.PID]
		j := len(list)
		for k := range list {
			if list[k].Seq > p.Seq {
				j = k
				break
			}
		}
		list = append(list, Packet{})
		copy(list[j+1:], list[j:])
		list[j] = p
		s.ByPID[p.PID] = list
	}

	for off := 0; off+188 <= len(ts); off += 188 {
		raw := append([]byte(nil), ts[off:off+188]...)
		if raw[0] != 0x47 {
			return nil, fmt.Errorf("ingest: packet at offset %d has no sync byte", off)
		}
		pid := uint16(raw[1]&0x1f)<<8 | uint16(raw[2])
		hasPayload := raw[3]&0x10 != 0
		cc := raw[3] & 0x0f
		if ControlPIDs(pid) {
			s.Control = append(s.Control, Packet{PID: pid, CC: cc, Raw: raw})
			continue
		}
		if !hasPayload {
			continue
		}
		st := state[pid]
		if st == nil {
			st = &pidState{cc: cc, lastEmit: -1}
			state[pid] = st
			st.lastEmit = emit(Packet{PID: pid, Seq: 0, CC: cc, Raw: raw})
			continue
		}
		if cc == st.cc {
			// A repeated packet must not be counted twice.
			s.Duplicates++
			continue
		}
		if st.pending == nil && cc == (st.cc+15)%16 {
			// Backward step: hold and let the next in-order packet anchor it.
			held := raw
			st.pending = &held
			st.pendingCC = cc
			continue
		}
		// advance is the number of packet slots consumed since the previous
		// packet, including any lost ones. A 4-bit counter cannot distinguish
		// a loss of 16 from none; treat 0 as 16.
		adv := uint32((int(cc) - int(st.cc) + 16) % 16)
		if adv == 0 {
			adv = 16
		}
		st.seq += adv
		if st.pending != nil {
			// The held packet fits immediately before the packet emitted just
			// before this one: insert it at the earlier packet's slot.
			seq := uint32(0)
			if st.lastSeq > 0 {
				seq = st.lastSeq - 1
			}
			held := Packet{PID: pid, Seq: seq, CC: st.pendingCC, Raw: *st.pending}
			if st.lastEmit >= 0 {
				insertAt(st.lastEmit, held)
				st.lastEmit++
			} else {
				st.lastEmit = emit(held)
			}
			s.Reordered++
			st.pending = nil
		}
		st.cc = cc
		p := Packet{PID: pid, Seq: st.seq, CC: cc, Raw: raw}
		st.lastEmit = emit(p)
		st.lastSeq = st.seq
	}
	// A reordered packet held at end of stream has no following packet to
	// anchor against; place it after the last packet of its PID.
	for pid, st := range state {
		if st.pending == nil {
			continue
		}
		p := Packet{PID: pid, Seq: st.seq + 1, CC: st.pendingCC, Raw: *st.pending}
		emit(p)
		s.Reordered++
		st.pending = nil
	}
	return s, nil
}

// Rebuild splices retransmitted packets into the primary stream, preserving
// the original arrival order as closely as the log allows. Packets still
// missing keep no slot, so the demuxer later reports a continuity gap for
// them. Control packets (PAT/PMT) are emitted first, in arrival order.
func Rebuild(ts []byte, log *Log) ([]byte, Report, error) {
	s, err := Scan(ts)
	if err != nil {
		return nil, Report{}, err
	}
	rep := Report{}
	if log != nil {
		rep.BadLines = log.Bad
		rep.FirstBadLine = log.FirstBad
	}
	// seenSeq tracks which primary sequences each PID actually delivered; the
	// stored payload map itself is only used for its values and is never
	// iterated, keeping output order independent of map iteration.
	stored := map[uint16]map[uint32][]byte{}
	pids := make([]uint16, 0, len(s.ByPID))
	for pid := range s.ByPID {
		pids = append(pids, pid)
	}
	sort.Slice(pids, func(i, j int) bool { return pids[i] < pids[j] })
	var recovered []Recovered
	for _, pid := range pids {
		var observed []SeqSource
		stored[pid] = map[uint32][]byte{}
		for _, p := range s.ByPID[pid] {
			observed = append(observed, SeqSource{PID: pid, Seq: p.Seq, CC: p.CC})
			stored[pid][p.Seq] = p.Raw
		}
		rec, r := Recover(pid, observed, log)
		recovered = append(recovered, rec...)
		rep.Received += r.Received
		rep.Retransmitted += r.Retransmitted
		rep.Duplicates += r.Duplicates
		rep.LostBefore += r.LostBefore
		rep.LostAfter += r.LostAfter
		rep.Gaps = append(rep.Gaps, r.Gaps...)
		for _, rp := range rec {
			stored[pid][rp.Seq] = append([]byte{0x47}, rp.Data...)
		}
	}
	sort.Slice(rep.Gaps, func(i, j int) bool {
		if rep.Gaps[i].PID == rep.Gaps[j].PID {
			return rep.Gaps[i].First < rep.Gaps[j].First
		}
		return rep.Gaps[i].PID < rep.Gaps[j].PID
	})
	rep.Recovered = recovered
	// Build insertion anchors for retransmitted packets.
	insertBefore := map[int][]Packet{}
	// Order recovered packets fully before anchoring: recovered comes from a
	// map-keyed accumulation upstream, and any residual map order would show
	// up as nondeterministic splicing.
	sort.SliceStable(recovered, func(i, j int) bool {
		if recovered[i].PID != recovered[j].PID {
			return recovered[i].PID < recovered[j].PID
		}
		return recovered[i].Seq < recovered[j].Seq
	})
	// Each recovered packet is anchored to the first later primary packet of
	// its own PID; recovered packets that share an anchor are ordered by
	// (PID, Seq) at flush time.
	for _, rp := range recovered {
		raw := append([]byte{0x47}, rp.Data...)
		pkt := Packet{PID: rp.PID, Seq: rp.Seq, Raw: raw}
		anchor := -1
		for i, p := range s.Packets {
			if p.PID == rp.PID && p.Seq > rp.Seq {
				anchor = i
				break
			}
		}
		if anchor < 0 {
			// No later packet of this PID: place it after the last one.
			for i, p := range s.Packets {
				if p.PID == rp.PID {
					anchor = i + 1
				}
			}
		}
		if anchor < 0 {
			anchor = len(s.Packets)
		}
		insertBefore[anchor] = append(insertBefore[anchor], pkt)
	}
	out := make([]byte, 0, (len(s.Control)+len(s.Packets)+len(recovered))*188)
	for _, p := range s.Control {
		out = append(out, p.Raw...)
	}
	flush := func(i int) {
		// Recovered packets from different PIDs may share an anchor and even
		// a sequence number; order by (PID, Seq) so the spliced stream is
		// byte-identical across runs.
		pkts := insertBefore[i]
		sort.SliceStable(pkts, func(a, b int) bool {
			if pkts[a].PID != pkts[b].PID {
				return pkts[a].PID < pkts[b].PID
			}
			return pkts[a].Seq < pkts[b].Seq
		})
		for _, p := range pkts {
			out = append(out, p.Raw...)
		}
	}
	for i, p := range s.Packets {
		flush(i)
		out = append(out, p.Raw...)
	}
	flush(len(s.Packets))
	return out, rep, nil
}

// ControlPIDs reports whether pid carries PSI rather than media.
func ControlPIDs(pid uint16) bool {
	return pid == 0 || pid == 0x1000 || pid == 0x1fff
}

// ParseTSHeader decodes PID and payload presence from a 188-byte packet.
func ParseTSHeader(p []byte) (pid uint16, hasPayload bool, cc uint8, ok bool) {
	if len(p) < 4 || p[0] != 0x47 {
		return 0, false, 0, false
	}
	return uint16(binary.BigEndian.Uint16(p[1:3]) & 0x1fff), p[3]&0x10 != 0, p[3] & 0x0f, true
}
