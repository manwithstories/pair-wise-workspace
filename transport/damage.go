package transport

import (
	"math/rand"
)

// DamagePlan configures one deterministic link-damage simulation. The same
// plan and seed always produce the same packet stream, which is what makes
// repeated runs byte-identical.
type DamagePlan struct {
	// DuplicateRate is the per-packet probability of emitting a duplicate.
	DuplicateRate float64
	// ReorderRate is the probability a packet is swapped with a later one.
	ReorderRate float64
	// BurstLosses lists burst lengths to force at absolute group
	// boundaries; each entry drops that many consecutive packets.
	BurstLosses []int
	// BurstOffset shifts the first burst onto a later group so earlier
	// complete segments are retained before an unrecoverable boundary.
	BurstOffset int
	// SustainedDropRate models a bandwidth change: a baseline probability
	// that any single packet is dropped across the whole stream.
	SustainedDropRate float64
	// MaxLossPerGroup caps how many packets one group may lose; exceeding
	// it intentionally exercises the unrecoverable path.
	MaxLossPerGroup int
}

// DefaultRecoverablePlan returns a plan whose every group stays inside the
// two-packet recovery budget (used for the success/recovery paths).
func DefaultRecoverablePlan() DamagePlan {
	return DamagePlan{
		DuplicateRate:     0.05,
		ReorderRate:       0.10,
		SustainedDropRate: 0.0,
		BurstLosses:       []int{1, 2, 1},
		MaxLossPerGroup:   MaxRecoverableLoss,
	}
}

// OverLimitPlan forces a three-packet burst in one group to demonstrate
// the unrecoverable boundary and first-failure anchoring. The burst is
// scheduled a few groups in (offset 2) so earlier, complete segments are
// committed and retained before the failure boundary is reached.
func OverLimitPlan() DamagePlan {
	p := DefaultRecoverablePlan()
	p.BurstLosses = []int{0, 0, 3}
	p.BurstOffset = 2
	p.MaxLossPerGroup = 3
	return p
}

// Injector applies a DamagePlan to an ordered packet stream using a local
// rand.Rand seeded per rendition, so different renditions see independent
// damage while each individual stream stays reproducible.
type Injector struct {
	rng        *rand.Rand
	plan       DamagePlan
	lossCursor int
	// Stats records what the injector did, for the terminal report.
	Stats DamageStats
}

// DamageStats summarizes the damage applied to one rendition stream.
type DamageStats struct {
	Dropped     int
	Duplicated  int
	Reordered   int
	BurstDrops  int
	FirstDropAt int64 // absolute sequence of first drop, -1 if none
}

// NewInjector seeds a deterministic injector. seed is mixed with a layer
// salt by the caller so each rendition gets an independent RNG stream.
func NewInjector(seed int64, plan DamagePlan) *Injector {
	return &Injector{
		rng:   rand.New(rand.NewSource(seed)),
		plan:  plan,
		Stats: DamageStats{FirstDropAt: -1},
	}
}

// Apply transforms an in-order packet list into the damaged stream the
// receiver would observe: drops, duplicates and reordering, all decided by
// the seeded RNG plus the deterministic forced burst schedule.
func (in *Injector) Apply(packets []*Packet) []*Packet {
	lossByGroup := map[uint32]int{}
	// Pre-compute forced burst drops. Each burst is concentrated on a
	// single group; bursts are spread across groups in order so a 3-packet
	// burst stays inside one verification group and crosses its budget.
	forceDrop := map[uint32]int{}
	groups := distinctGroups(packets)
	slot := 0
	for _, burst := range in.plan.BurstLosses {
		if burst == 0 {
			slot++
			continue
		}
		idx := (slot + in.plan.BurstOffset) % len(groups)
		g := groups[idx]
		forceDrop[g] += burst
		slot++
	}

	type marked struct {
		pkt    *Packet
		dropped bool
	}
	work := make([]marked, len(packets))
	for i, p := range packets {
		drop := false
		if burst := forceDrop[p.Group]; burst > 0 && lossByGroup[p.Group] < burst {
			drop = true
			lossByGroup[p.Group]++
			in.Stats.BurstDrops++
		} else if in.rng.Float64() < in.plan.SustainedDropRate &&
			lossByGroup[p.Group] < in.plan.MaxLossPerGroup {
			drop = true
			lossByGroup[p.Group]++
		}
		if drop {
			in.Stats.Dropped++
			if in.Stats.FirstDropAt < 0 {
				in.Stats.FirstDropAt = int64(p.Seq)
			}
		}
		work[i] = marked{pkt: p, dropped: drop}
	}

	// Build the surviving source list first; this array is never mutated,
	// so duplication always references the packet's true bytes.
	var alive []*Packet
	for _, w := range work {
		if !w.dropped {
			alive = append(alive, w.pkt)
		}
	}
	out := make([]*Packet, 0, len(alive)*2)
	for i := 0; i < len(alive); i++ {
		cur := alive[i]
		// Deterministic duplication: two identical copies back to back.
		if in.rng.Float64() < in.plan.DuplicateRate {
			out = append(out, cur, cur)
			in.Stats.Duplicated++
		} else {
			out = append(out, cur)
		}
		// Deterministic reordering: swap this packet with a later survivor
		// inside the output slice, leaving the source array untouched.
		if in.rng.Float64() < in.plan.ReorderRate && i+1 < len(alive) {
			j := i + 1 + in.rng.Intn(len(alive)-i-1)
			// Swap the last emitted slot with the later packet's slot;
			// the later packet is re-emitted at its own turn so the set
			// of delivered packets stays exactly the surviving set.
			out[len(out)-1], alive[j] = alive[j], out[len(out)-1]
			in.Stats.Reordered++
		}
	}
	return out
}

func distinctGroups(packets []*Packet) []uint32 {
	seen := map[uint32]bool{}
	var out []uint32
	for _, p := range packets {
		if !seen[p.Group] {
			seen[p.Group] = true
			out = append(out, p.Group)
		}
	}
	return out
}
