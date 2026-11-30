package rtp

// Gap is an inclusive range of missing extended sequence numbers.
type Gap struct {
	Start uint64
	End   uint64
}

// Len returns the number of missing packets in the gap.
func (g Gap) Len() int { return int(g.End-g.Start) + 1 }

// RecoveryReport classifies every detected gap under the unified error
// model. Recovered gaps were restored by the limited retransmission
// simulation; unrecoverable gaps exceeded the recovery window and are
// counted explicitly — media content is never fabricated for them.
type RecoveryReport struct {
	Gaps          []Gap
	Recovered     int // packets restored via simulated retransmission
	Unrecoverable int // packets permanently lost
}

// Recoverer detects gaps in the extended sequence stream and applies a
// bounded retransmission policy.
type Recoverer struct {
	// MaxRetransmit is the largest gap (in packets) a single
	// retransmission round can restore.
	MaxRetransmit int
	// Window is the recovery horizon: gaps ending more than Window
	// packets behind the highest seen sequence can no longer be
	// retransmitted and are finalised as unrecoverable.
	Window int
}

// NewRecoverer returns a Recoverer with archive defaults.
func NewRecoverer() *Recoverer {
	return &Recoverer{MaxRetransmit: 8, Window: 512}
}

// FindGaps returns the inclusive missing ranges between the lowest and
// highest received extended sequence numbers. received must be sorted.
func FindGaps(received []uint64) []Gap {
	var gaps []Gap
	if len(received) < 2 {
		return gaps
	}
	prev := received[0]
	for _, s := range received[1:] {
		if s > prev+1 {
			gaps = append(gaps, Gap{Start: prev + 1, End: s - 1})
		}
		prev = s
	}
	return gaps
}

// Recover classifies the gaps in a received stream. A gap is recoverable
// when it fits in one retransmission round and still lies inside the
// recovery window relative to the newest packet.
func (r *Recoverer) Recover(received []uint64) RecoveryReport {
	var rep RecoveryReport
	if len(received) == 0 {
		return rep
	}
	newest := received[len(received)-1]
	for _, g := range FindGaps(received) {
		withinWindow := int(newest-g.End) <= r.Window
		switch {
		case g.Len() <= r.MaxRetransmit && withinWindow:
			rep.Recovered += g.Len()
		default:
			rep.Unrecoverable += g.Len()
			rep.Gaps = append(rep.Gaps, g)
		}
	}
	return rep
}

// StreamRecoverer classifies gaps incrementally in arrival order. A gap
// opens when the stream jumps forward, closes if a late or retransmitted
// packet fills it, and is finalised once the newest packet has moved
// Window past it (or at stream end). A finalised gap is recoverable when
// a single retransmission round covers it; larger gaps are counted
// unrecoverable. Media content is never fabricated.
type StreamRecoverer struct {
	Rec           Recoverer
	maxSeen       uint64
	started       bool
	open          []Gap
	Recovered     int
	Unrecoverable int
}

// NewStreamRecoverer returns a StreamRecoverer with archive defaults.
func NewStreamRecoverer() *StreamRecoverer {
	return &StreamRecoverer{Rec: *NewRecoverer()}
}

// Observe folds one arrived (deduplicated) extended sequence number into
// the recovery tally.
func (s *StreamRecoverer) Observe(seq uint64) {
	if !s.started {
		s.started, s.maxSeen = true, seq
		return
	}
	if seq <= s.maxSeen {
		s.fill(seq) // late arrival closes (part of) an open gap
		return
	}
	if seq > s.maxSeen+1 {
		s.open = append(s.open, Gap{Start: s.maxSeen + 1, End: seq - 1})
	}
	s.maxSeen = seq
	s.finalize(false)
}

// Close finalises every still-open gap at end of stream.
func (s *StreamRecoverer) Close() { s.finalize(true) }

// fill removes seq from the open gap containing it, splitting if needed.
func (s *StreamRecoverer) fill(seq uint64) {
	for i, g := range s.open {
		if seq < g.Start || seq > g.End {
			continue
		}
		switch {
		case g.Start == g.End:
			s.open = append(s.open[:i], s.open[i+1:]...)
		case seq == g.Start:
			s.open[i].Start++
		case seq == g.End:
			s.open[i].End--
		default:
			s.open = append(s.open, Gap{Start: seq + 1, End: g.End})
			s.open[i].End = seq - 1
		}
		return
	}
}

func (s *StreamRecoverer) finalize(all bool) {
	keep := s.open[:0]
	for _, g := range s.open {
		if !all && int(s.maxSeen-g.End) <= s.Rec.Window {
			keep = append(keep, g)
			continue
		}
		if g.Len() <= s.Rec.MaxRetransmit {
			s.Recovered += g.Len()
		} else {
			s.Unrecoverable += g.Len()
		}
	}
	s.open = keep
}

// Reorder sorts packets by extended sequence number (stable on arrival
// time) and reports how many packets arrived out of order — the
// retransmission-free part of recovery.
func Reorder(pkts []*Packet) (sorted []*Packet, reordered int) {
	sorted = make([]*Packet, len(pkts))
	copy(sorted, pkts)
	// insertion sort: stable and cheap for nearly-sorted streams
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j].ExtSeq < sorted[j-1].ExtSeq; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	// count arrivals that broke sequence order in the original stream
	var maxArr uint64
	started := false
	for _, p := range pkts {
		if !started || p.ExtSeq > maxArr {
			maxArr = p.ExtSeq
			started = true
		} else if p.ExtSeq < maxArr {
			reordered++
		}
	}
	return sorted, reordered
}
