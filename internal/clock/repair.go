package clock

import (
	"fmt"
	"sort"

	"archive/internal/model"
)

// WrapModulus is the 32-bit timestamp counter period repaired here.
const WrapModulus int64 = 1 << 32

// ambiguityBand: a jump whose distance to half the modulus is smaller
// than this band cannot be assigned a unique wrap cycle and the whole
// window is quarantined instead of fabricating continuous time.
const ambiguityBand = WrapModulus / 16

// driftSnapDen bounds the denominator of the estimated drift ratio.
const driftSnapDen = 1000

// Window is one repaired segment-sized group of packets. Quarantined
// windows carry the raw (unrepaired) packets for audit only.
type Window struct {
	Packets     []model.PacketRecord
	Quarantined bool
	Events      []model.ErrorRecord
}

// Repairer unwraps 32-bit timestamp wraps and estimates per-window drift
// for a single track, streaming with a bounded packet window so memory
// does not grow with asset duration.
type Repairer struct {
	asset  string
	stream int
	window int
	drift  bool // estimate drift (video cadence tracks only)

	buf      []model.PacketRecord
	cycle    int64 // current wrap cycle offset (multiple of WrapModulus)
	prevPTS  int64 // last unwrapped PTS
	havePrev bool
	reanchor bool // previous window was quarantined
	lastDTS  int64
	haveDTS  bool
	baseline int64 // nominal per-packet duration (median of first window)
}

// NewRepairer creates a per-track repairer; window is the segment size
// in packets used for drift estimation and quarantine isolation. Drift
// estimation is only meaningful for fixed-cadence (video) tracks.
func NewRepairer(asset string, stream, window int, drift bool) *Repairer {
	return &Repairer{asset: asset, stream: stream, window: window, drift: drift}
}

// Add buffers one packet in decode order and returns a completed window
// when the segment boundary is reached, otherwise nil.
func (r *Repairer) Add(p model.PacketRecord) *Window {
	r.buf = append(r.buf, p)
	if len(r.buf) >= r.window {
		w := r.process(r.buf)
		r.buf = nil
		return &w
	}
	return nil
}

// Flush processes any trailing partial window. Must be called once at
// end of stream.
func (r *Repairer) Flush() *Window {
	if len(r.buf) == 0 {
		return nil
	}
	w := r.process(r.buf)
	r.buf = nil
	return &w
}

func (r *Repairer) process(pkts []model.PacketRecord) Window {
	w := Window{}
	if r.reanchor {
		r.cycle, r.havePrev = 0, false
		r.reanchor = false
	}
	out := make([]model.PacketRecord, 0, len(pkts))
	for _, p := range pkts {
		up, delta, ambig, wrapped := r.unwrap(p.PTS)
		if ambig {
			// Half-interval rule cannot pick a unique cycle: isolate the
			// whole window, never fabricate continuous time.
			ev := model.NewError(model.ErrClockWrapAmbig, r.asset, true,
				fmt.Sprintf("pts jump %d within half-modulus ambiguity band", delta))
			ev.StreamIndex = r.stream
			ev.PacketIndex = p.PacketIndex
			w.Events = append(w.Events, ev)
			w.Quarantined = true
			w.Packets = append([]model.PacketRecord(nil), pkts...)
			r.reanchor = true
			r.havePrev = false
			return w
		}
		if wrapped {
			ev := model.NewError(model.ErrClockWrap, r.asset, true,
				fmt.Sprintf("32-bit timestamp wrap unrolled at cycle offset %d", r.cycle))
			ev.StreamIndex = r.stream
			ev.PacketIndex = p.PacketIndex
			w.Events = append(w.Events, ev)
		}
		p.PTS = up
		p.DTS = p.DTS + r.cycle
		out = append(out, p)
		r.prevPTS = up
		r.havePrev = true
	}
	w.Packets = r.repairDrift(out, &w)
	r.checkOrder(w.Packets, &w)
	return w
}

// unwrap maps raw PTS onto the continuous axis using the current cycle,
// folding jumps larger than a quarter period back by whole modulus
// multiples. It reports the chosen delta, whether it falls inside the
// half-modulus ambiguity band, and whether the cycle changed.
func (r *Repairer) unwrap(raw int64) (unwrapped, delta int64, ambig, wrapped bool) {
	if !r.havePrev {
		return raw + r.cycle, 0, false, false
	}
	best := raw + r.cycle
	bestDelta := best - r.prevPTS
	for _, c := range []int64{r.cycle - WrapModulus, r.cycle + WrapModulus} {
		d := raw + c - r.prevPTS
		if abs(d) < abs(bestDelta) {
			best, bestDelta = raw+c, d
		}
	}
	if abs(abs(bestDelta)-WrapModulus/2) <= ambiguityBand {
		return 0, bestDelta, true, false
	}
	newCycle := best - raw
	wrapped = newCycle != r.cycle
	r.cycle = newCycle
	return best, bestDelta, false, wrapped
}

// repairDrift estimates the segment clock ratio against the track
// baseline cadence (median duration of its first window) and rescales
// the window when the snapped rational deviates from 1/1. Deviations
// beyond 20% are structural, not clock drift, and are left untouched.
func (r *Repairer) repairDrift(pkts []model.PacketRecord, w *Window) []model.PacketRecord {
	if len(pkts) < 2 || !r.drift {
		return pkts
	}
	if r.baseline == 0 {
		r.baseline = medianDuration(pkts)
	}
	if r.baseline <= 0 {
		return pkts
	}
	first, last := pkts[0], pkts[len(pkts)-1]
	// Nominal span: each duration snapped to the nearest baseline
	// multiple, so legitimate VFR gaps do not masquerade as drift while
	// a uniformly stretched cadence (every tick off by a small ratio)
	// is measured exactly.
	var nominal int64
	for _, p := range pkts {
		n := (p.Duration + r.baseline/2) / r.baseline
		if n < 1 {
			n = 1
		}
		nominal += n * r.baseline
	}
	actual := last.DTS + last.Duration - first.DTS
	if actual <= 0 {
		return pkts
	}
	drift := Approx(model.Rational{Num: actual, Den: nominal}, driftSnapDen)
	if drift.Num == drift.Den {
		return pkts
	}
	dev := Float(model.Rational{Num: drift.Num - drift.Den, Den: drift.Den})
	if dev < 0 {
		dev = -dev
	}
	if dev < 1e-4 || dev > 0.2 {
		return pkts
	}
	ev := model.NewError(model.ErrClockDrift, r.asset, true,
		fmt.Sprintf("segment drift %d/%d corrected", drift.Num, drift.Den))
	ev.StreamIndex = r.stream
	ev.PacketIndex = first.PacketIndex
	w.Events = append(w.Events, ev)
	inv := model.Rational{Num: drift.Den, Den: drift.Num}
	base := first.DTS
	for i := range pkts {
		pkts[i].PTS = base + MulRat(pkts[i].PTS-base, inv)
		pkts[i].DTS = base + MulRat(pkts[i].DTS-base, inv)
	}
	return pkts
}

// medianDuration returns the median packet duration of the window.
func medianDuration(pkts []model.PacketRecord) int64 {
	durs := make([]int64, 0, len(pkts))
	for _, p := range pkts {
		durs = append(durs, p.Duration)
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	return durs[len(durs)/2]
}

// checkOrder verifies decode (DTS) order stays valid after repair.
func (r *Repairer) checkOrder(pkts []model.PacketRecord, w *Window) {
	for _, p := range pkts {
		if r.haveDTS && p.DTS < r.lastDTS {
			ev := model.NewError(model.ErrClockOrder, r.asset, false,
				fmt.Sprintf("dts %d regresses below %d after repair", p.DTS, r.lastDTS))
			ev.StreamIndex = r.stream
			ev.PacketIndex = p.PacketIndex
			w.Events = append(w.Events, ev)
		}
		r.lastDTS, r.haveDTS = p.DTS, true
	}
}
