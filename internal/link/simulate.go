// Package link simulates the in-process relay link. It perturbs each
// representation layer's packet stream with duplicates, bounded reordering,
// burst loss and per-anchor bandwidth changes. The simulation is fully
// deterministic for a given seed and layer, and it never rewrites a packet's
// media timestamp.
package link

import (
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"sort"

	"relay/internal/clock"
	"relay/internal/fanout"
	"relay/internal/fault"
)

// BandwidthSegment states the capacity available from FromFrame onward. A
// change applies to the first anchor starting at or after FromFrame; earlier
// packets are unaffected and no timestamp is ever rewritten.
type BandwidthSegment struct {
	FromFrame        int64
	PacketsPerSecond int
}

// Profile configures one deterministic simulation run.
type Profile struct {
	Seed           int64
	DuplicatePct   int // 0..100 chance a packet is sent twice
	ReorderPct     int // 0..100 chance a packet is displaced
	ReorderWindow  int // packets a receiver can reassemble
	OutOfWindowPct int // 0..100 chance a displaced packet overshoots the window
	BurstEvery     int // start a loss burst every N packets (0 = none)
	BurstLen       int // packets dropped per burst
	Bandwidth      []BandwidthSegment
	MaxQueue       int64 // media frames buffered before backpressure (0 = 2 s)
}

// Delivered is one packet as seen by the receiver.
type Delivered struct {
	Packet fanout.Packet
}

// Report summarises one layer's simulated run.
type Report struct {
	Layer      fanout.Kind
	Sent       int
	Delivered  int
	Duplicated int
	LostBurst  int
	Reordered  int
	// LostOutOfOrder counts packets displaced past the reassembly window.
	// The receiver cannot place them, so they surface as holes for FEC or
	// the silence policy even though the bytes did arrive.
	LostOutOfOrder int
	Backpressure   bool
	MaxQueueFrames int64
	Switches       int
}

// Clone returns the profile with a separately owned bandwidth slice.
func (p Profile) Clone() Profile {
	p.Bandwidth = append([]BandwidthSegment(nil), p.Bandwidth...)
	return p
}

// Validate checks profile bounds.
func (p Profile) Validate() error {
	bad := func(msg string) error {
		return fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "link.profile", msg)
	}
	if p.DuplicatePct < 0 || p.DuplicatePct > 100 {
		return bad(fmt.Sprintf("duplicate percentage %d outside 0..100", p.DuplicatePct))
	}
	if p.ReorderPct < 0 || p.ReorderPct > 100 {
		return bad(fmt.Sprintf("reorder percentage %d outside 0..100", p.ReorderPct))
	}
	if p.ReorderWindow < 0 {
		return bad("negative reorder window")
	}
	if p.OutOfWindowPct < 0 || p.OutOfWindowPct > 100 {
		return bad(fmt.Sprintf("out-of-window percentage %d outside 0..100", p.OutOfWindowPct))
	}
	if p.OutOfWindowPct > 0 && p.ReorderWindow == 0 {
		return bad("out-of-window reordering needs a nonzero window")
	}
	if p.BurstEvery < 0 || p.BurstLen < 0 {
		return bad("negative burst parameters")
	}
	if p.BurstEvery == 1 && p.BurstLen > 0 {
		return bad("burst interval 1 would drop every packet")
	}
	last := int64(-1)
	for _, s := range p.Bandwidth {
		if s.FromFrame < last {
			return bad("bandwidth segments must be sorted by frame")
		}
		if s.PacketsPerSecond < 1 {
			return bad("bandwidth capacity must be positive")
		}
		last = s.FromFrame
	}
	return nil
}

// arrival is an internal scheduling record. key is the reassembly position;
// sending order is packet sequence.
type arrival struct {
	pkt fanout.Packet
	key int
}

// Simulate runs one layer's packets through the link. Packets must already be
// in sequence order. Deliveries come back in arrival order and every
// delivered packet keeps its original RelayStart.
func Simulate(pkts []fanout.Packet, p Profile) ([]Delivered, Report, error) {
	if err := p.Validate(); err != nil {
		return nil, Report{}, err
	}
	if len(pkts) == 0 {
		return nil, Report{}, nil
	}
	layer := pkts[0].Layer
	rep := Report{Layer: layer, Sent: len(pkts)}
	rng := newRNG(p.Seed, layer)

	var live []arrival
	for i := 0; i < len(pkts); i++ {
		if p.BurstEvery > 0 && p.BurstLen > 0 && i > 0 && i%p.BurstEvery == 0 {
			for k := 0; k < p.BurstLen && i+k < len(pkts); k++ {
				rep.LostBurst++
			}
			i += p.BurstLen - 1
			continue
		}
		pkt := pkts[i]
		key := i
		if p.ReorderPct > 0 && p.ReorderWindow > 0 && rng.IntN(100) < p.ReorderPct {
			// One displacement in four overshoots the reassembly window.
			// The receiver then cannot place the packet and reports a hole;
			// the timestamp itself is never rewritten.
			// Displace between 1 and the window. A nonzero
			// OutOfWindowPct additionally displaces past it, which the
			// receiver reports as a hole.
			span := p.ReorderWindow
			if p.OutOfWindowPct > 0 && rng.IntN(100) < p.OutOfWindowPct {
				span = 2 * p.ReorderWindow
			}
			key = i + 1 + rng.IntN(span)
			rep.Reordered++
		}
		if key-i > p.ReorderWindow && p.ReorderWindow > 0 {
			rep.LostOutOfOrder++
			continue
		}
		live = append(live, arrival{pkt: pkt, key: key})
		if p.DuplicatePct > 0 && rng.IntN(100) < p.DuplicatePct {
			// Injected copies are reported by the receiver side below.
			live = append(live, arrival{pkt: pkt, key: key})
		}
	}

	// Deliver strictly in reassembly order; identical keys keep send order.
	sort.SliceStable(live, func(a, b int) bool { return live[a].key < live[b].key })

	limit := p.MaxQueue
	if limit <= 0 {
		limit = 2 * int64(clock.RelayRate) // two seconds of media
	}
	segments := p.Bandwidth
	if len(segments) == 0 {
		segments = []BandwidthSegment{{FromFrame: 0, PacketsPerSecond: 1 << 24}}
	}
	if segments[0].FromFrame != 0 {
		segments = append([]BandwidthSegment{{FromFrame: 0, PacketsPerSecond: segments[0].PacketsPerSecond}}, segments...)
	}

	var out []Delivered
	segIdx := 0
	anchorStart := int64(0)
	next := 0
	seen := map[deliveryKeyType]bool{}
	for next < len(live) {
		// Advance the segment cursor exactly at anchor boundaries; the
		// cursor only ever moves forward, so earlier anchors are unchanged.
		for segIdx+1 < len(segments) && anchorStart >= segments[segIdx+1].FromFrame {
			segIdx++
			rep.Switches++
		}
		budget := segments[segIdx].PacketsPerSecond / 10 // packets per 100 ms
		if budget < 1 {
			budget = 1
		}
		anchorEnd := anchorStart + clock.KeyframeEvery
		var queuedFrames int64
		for budget > 0 && next < len(live) {
			a := live[next]
			if a.pkt.RelayStart >= anchorEnd {
				break
			}
			next++
			key := deliveryKey(a.pkt)
			if seen[key] {
				// Every copy after the first is counted exactly once at the
				// receiver and never trusted twice. A parity packet shares
				// its sequence number with the data packet it protects, so
				// the parity bit is part of the key.
				rep.Duplicated++
				continue
			}
			seen[key] = true
			queuedFrames += int64(a.pkt.Frames)
			out = append(out, Delivered{Packet: a.pkt})
			rep.Delivered++
			budget--
		}
		// Remaining packets in this anchor stay queued at the link and are
		// counted against the media buffer bound.
		for k := next; k < len(live) && live[k].pkt.RelayStart < anchorEnd; k++ {
			queuedFrames += int64(live[k].pkt.Frames)
		}
		if queuedFrames > rep.MaxQueueFrames {
			rep.MaxQueueFrames = queuedFrames
		}
		if queuedFrames > limit {
			rep.Backpressure = true
			return out, rep, fault.New(fault.ClassInvariant, fault.CodeBackpressure, "link.simulate",
				fmt.Sprintf("layer %s queue %d frames exceeds %d frame limit", layer, queuedFrames, limit))
		}
		anchorStart = anchorEnd
	}
	return out, rep, nil
}

type deliveryKeyType struct {
	seq    uint64
	parity bool
}

func deliveryKey(p fanout.Packet) deliveryKeyType {
	return deliveryKeyType{seq: p.Seq, parity: p.IsParity}
}

func newRNG(seed int64, layer fanout.Kind) *rand.Rand {
	h := fnv.New64a()
	h.Write([]byte(layer))
	hi := uint64(seed) ^ h.Sum64()
	return rand.New(rand.NewPCG(hi, uint64(seed)*0x9e3779b97f4a7c15+0x2545F4914F6CDD1D))
}
