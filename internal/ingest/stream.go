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
}

// Scan splits a transport stream into packets and assigns each elementary
// packet a sequence number derived from its continuity counter. A gap in the
// continuity counter advances the sequence by the number of missing packets,
// so sequence numbers stay comparable with the retransmission log even when
// the primary capture lost packets.
func Scan(ts []byte) (*Stream, error) {
	s := &Stream{ByPID: map[uint16][]Packet{}}
	type pidState struct {
		seq  uint32
		cc   uint8
		seen bool
	}
	state := map[uint16]*pidState{}
	s.BadTail = len(ts) % 188
	for off := 0; off+188 <= len(ts); off += 188 {
		raw := append([]byte(nil), ts[off:off+188]...)
		if raw[0] != 0x47 {
			return nil, fmt.Errorf("ingest: packet at offset %d has no sync byte", off)
		}
		pid := uint16(raw[1]&0x1f)<<8 | uint16(raw[2])
		hasPayload := raw[3]&0x10 != 0
		cc := raw[3] & 0x0f
		if pid == 0 || pid == 0x1000 || pid == 0x1fff {
			s.Control = append(s.Control, Packet{PID: pid, CC: cc, Raw: raw})
			continue
		}
		if !hasPayload {
			continue
		}
		st := state[pid]
		if st == nil {
			st = &pidState{cc: cc, seen: true}
			state[pid] = st
		} else if cc == st.cc {
			// A repeated packet must not be counted twice.
			s.Duplicates++
			continue
		} else {
			// advance is the number of packet slots consumed since the
			// previous packet, including any lost ones. A 4-bit counter
			// cannot distinguish a loss of 16 from none; treat 0 as 16.
			adv := uint32((int(cc) - int(st.cc) + 16) % 16)
			if adv == 0 {
				adv = 16
			}
			st.seq += adv
			st.cc = cc
		}
		p := Packet{PID: pid, Seq: st.seq, CC: cc, Raw: raw}
		s.Packets = append(s.Packets, p)
		s.ByPID[pid] = append(s.ByPID[pid], p)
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
		if anchor >= 0 {
			insertBefore[anchor] = append(insertBefore[anchor], pkt)
			continue
		}
		// Append after the last primary packet of this PID (or at the end).
		last := -1
		for i, p := range s.Packets {
			if p.PID == rp.PID {
				last = i
			}
		}
		insertBefore[last+1] = append(insertBefore[last+1], pkt)
	}
	out := make([]byte, 0, (len(s.Control)+len(s.Packets)+len(recovered))*188)
	for _, p := range s.Control {
		out = append(out, p.Raw...)
	}
	flush := func(i int) {
		pkts := insertBefore[i]
		sort.Slice(pkts, func(a, b int) bool { return pkts[a].Seq < pkts[b].Seq })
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
