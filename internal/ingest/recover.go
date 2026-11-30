// Package ingest recovers lost transport packets from a retransmission log.
// A retransmission log records, per PID, the original packet payload and its
// continuity counter. Recovery inserts each missing payload exactly once;
// duplicates in the log are counted but never inserted twice. Gaps that remain
// unresolved keep a marker with the first missing sequence number.
package ingest

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// Rec is one entry of a retransmission log.
type Rec struct {
	PID uint16
	Seq uint32
	CC  uint8
	// Payload is the TS packet body including the 4-byte TS header, i.e. the
	// full 188-byte packet after the sync byte.
	Payload []byte
	// Truncated marks a record whose payload is shorter than a full packet.
	Truncated bool
}

// Log is a parsed retransmission log.
type Log struct {
	Recs     []Rec
	ByPID    map[uint16][]Rec
	Duplic   int // duplicate (PID,Seq) entries ignored
	Bad      int // malformed lines
	FirstBad int // 1-based line number of the first malformed record
}

// ParseLog parses the textual retransmission log format:
//
//	PID SEQ CC HEXPAYLOAD
//
// Whitespace separates fields; "#" starts a comment line.
func ParseLog(r io.Reader) (*Log, error) {
	log := &Log{ByPID: map[uint16][]Rec{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			log.Bad++
			if log.FirstBad == 0 {
				log.FirstBad = lineNo
			}
			continue
		}
		pid64, err := strconv.ParseUint(fields[0], 0, 16)
		if err != nil {
			log.Bad++
			if log.FirstBad == 0 {
				log.FirstBad = lineNo
			}
			continue
		}
		seq64, err := strconv.ParseUint(fields[1], 0, 32)
		if err != nil {
			log.Bad++
			if log.FirstBad == 0 {
				log.FirstBad = lineNo
			}
			continue
		}
		cc64, err := strconv.ParseUint(fields[2], 0, 8)
		if err != nil {
			log.Bad++
			if log.FirstBad == 0 {
				log.FirstBad = lineNo
			}
			continue
		}
		payload, err := hex.DecodeString(fields[3])
		if err != nil {
			log.Bad++
			if log.FirstBad == 0 {
				log.FirstBad = lineNo
			}
			continue
		}
		rec := Rec{PID: uint16(pid64), Seq: uint32(seq64), CC: uint8(cc64), Payload: payload, Truncated: len(payload) != 187}
		log.Recs = append(log.Recs, rec)
		log.ByPID[rec.PID] = append(log.ByPID[rec.PID], rec)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("ingest: reading retransmission log: %w", err)
	}
	for pid := range log.ByPID {
		sort.SliceStable(log.ByPID[pid], func(i, j int) bool { return log.ByPID[pid][i].Seq < log.ByPID[pid][j].Seq })
	}
	return log, nil
}

// Gap is an unresolved hole in a PID's sequence.
type Gap struct {
	PID     uint16
	Missing int // number of packets missing
	First   uint32
	Last    uint32
}

// Error implements the error interface.
func (g Gap) Error() string {
	return fmt.Sprintf("ingest: PID 0x%04x has %d unrecovered packet(s), first missing seq %d", g.PID, g.Missing, g.First)
}

// Recovered records one packet restored from the log.
type Recovered struct {
	PID  uint16
	Seq  uint32
	Data []byte
}

// Report is the outcome of a recovery pass.
type Report struct {
	// Received counts original packets seen in the primary stream.
	Received int
	// Retransmitted counts packets supplied from the log.
	Retransmitted int
	// Duplicates counts log entries that repeated an already-inserted packet.
	Duplicates int
	// LostBefore is the number of holes present before recovery.
	LostBefore int
	// LostAfter is the number of holes left after recovery.
	LostAfter int
	// Gaps lists unresolved holes in first-sequence order.
	Gaps []Gap
	// Recovered lists restored packets in insertion order.
	Recovered []Recovered
	// BadLines counts malformed log lines.
	BadLines int
	// FirstBadLine is the 1-based line of the first malformed log record.
	FirstBadLine int
}

// RecoveryRate returns the fraction of originally lost packets that were
// restored, in [0,1].
func (r Report) RecoveryRate() float64 {
	if r.LostBefore == 0 {
		return 1
	}
	restored := r.LostBefore - r.LostAfter
	return float64(restored) / float64(r.LostBefore)
}

// FirstGap returns the first unresolved gap in PID/sequence order, if any.
func (r Report) FirstGap() (Gap, bool) {
	if len(r.Gaps) == 0 {
		return Gap{}, false
	}
	return r.Gaps[0], true
}

// SeqSource is a stream of observed packet sequence numbers and payloads.
// The ingest stage uses it to detect holes before consulting the log.
type SeqSource struct {
	PID uint16
	Seq uint32
	CC  uint8
}

// Recover compares the observed primary sequence (seqs, strictly increasing)
// to the retransmission log and returns the complete, ordered packet list
// with duplicates removed and holes filled. Packets are ordered by Seq.
func Recover(pid uint16, observed []SeqSource, log *Log) ([]Recovered, Report) {
	rep := Report{}
	if log != nil {
		rep.BadLines = log.Bad
		rep.FirstBadLine = log.FirstBad
	}
	have := map[uint32]bool{}
	for _, o := range observed {
		if o.PID != pid {
			continue
		}
		if have[o.Seq] {
			rep.Duplicates++
			continue
		}
		have[o.Seq] = true
		rep.Received++
	}
	seqs := make([]uint32, 0, len(have))
	for s := range have {
		seqs = append(seqs, s)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	// Determine expected span from observed + log sequences.
	low, high := uint32(0), uint32(0)
	init := false
	for _, s := range seqs {
		if !init || s < low {
			low = s
		}
		if !init || s > high {
			high = s
		}
		init = true
	}
	var logRecs []Rec
	if log != nil {
		logRecs = log.ByPID[pid]
	}
	for _, r := range logRecs {
		if !init || r.Seq < low {
			low = r.Seq
		}
		if !init || r.Seq > high {
			high = r.Seq
		}
		init = true
	}
	if !init {
		return nil, rep
	}
	// Count holes before recovery.
	for s := low; s <= high; s++ {
		if !have[s] {
			rep.LostBefore++
		}
	}
	// Insert log packets exactly once.
	for _, r := range logRecs {
		if r.Seq < low || r.Seq > high {
			continue
		}
		if have[r.Seq] {
			if r.Truncated {
				continue
			}
			// Already present from the primary stream.
			continue
		}
		if r.Truncated {
			// A partial retransmission cannot restore the packet.
			continue
		}
		have[r.Seq] = true
		rep.Retransmitted++
		rep.Recovered = append(rep.Recovered, Recovered{PID: r.PID, Seq: r.Seq, Data: r.Payload})
	}
	// Enumerate remaining holes.
	var gap *Gap
	for s := low; s <= high; s++ {
		if have[s] {
			if gap != nil {
				rep.Gaps = append(rep.Gaps, *gap)
				gap = nil
			}
			continue
		}
		rep.LostAfter++
		if gap == nil {
			gap = &Gap{PID: pid, First: s, Last: s, Missing: 1}
		} else {
			gap.Last = s
			gap.Missing++
		}
	}
	if gap != nil {
		rep.Gaps = append(rep.Gaps, *gap)
	}
	sort.Slice(rep.Gaps, func(i, j int) bool { return rep.Gaps[i].First < rep.Gaps[j].First })
	sort.SliceStable(rep.Recovered, func(i, j int) bool { return rep.Recovered[i].Seq < rep.Recovered[j].Seq })
	return rep.Recovered, rep
}

// Build completes a primary packet stream using the log. Each input packet is
// 188 bytes with the sync byte omitted (187 payload bytes), matching the log
// format. Output packets are 188 bytes including the sync byte, ordered by
// sequence; unresolved holes are returned as markers.
func Build(pid uint16, primary []Rec, log *Log) ([]byte, []Gap, error) {
	if len(primary) == 0 && log == nil {
		return nil, nil, fmt.Errorf("ingest: no primary packets for PID 0x%04x", pid)
	}
	var observed []SeqSource
	for _, r := range primary {
		observed = append(observed, SeqSource{PID: r.PID, Seq: r.Seq, CC: r.CC})
	}
	_, rep := Recover(pid, observed, log)
	have := map[uint32][]byte{}
	for _, r := range primary {
		if !r.Truncated {
			have[r.Seq] = r.Payload
		}
	}
	for _, r := range rep.Recovered {
		have[r.Seq] = r.Data
	}
	low := uint32(0)
	high := uint32(0)
	first := true
	for s := range have {
		if first || s < low {
			low = s
		}
		if first || s > high {
			high = s
		}
		first = false
	}
	var out []byte
	for s := low; s <= high; s++ {
		p, ok := have[s]
		if !ok {
			continue
		}
		out = append(out, 0x47)
		out = append(out, p...)
	}
	return out, rep.Gaps, nil
}

// EncodeRec serialises a record in the log text format.
func EncodeRec(pid uint16, seq uint32, cc uint8, payload []byte) string {
	return fmt.Sprintf("0x%04x %d %d %s", pid, seq, cc, hex.EncodeToString(payload))
}

// ParseSeq reads a big-endian sequence number (helper for binary logs).
func ParseSeq(b []byte) uint32 {
	if len(b) < 4 {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}
