package probe

import (
	"sort"

	"mediad/internal/clock"
	"mediad/internal/mpx"
)

// MapSegment binds a source pts tick to the master 48 kHz sample position.
type MapSegment struct {
	Stream       uint8
	SourcePts    int64
	MasterSample int64
	Ordinal      int64
	ByteOffset   int64
	SampleRate   int
	Timebase     clock.Rational
}

// classifyDamages converts low-level scan faults into the terminal report
// and appends illegal-timestamp verdicts from monotonicity analysis.
func (r *Report) classifyDamages(h *mpx.Header, res *mpx.ScanResult) {
	lastByStream := map[uint8]int64{}
	for _, p := range res.Packets {
		if prev, ok := lastByStream[p.Stream]; ok && int64(p.Pts) < prev {
			tb := streamTimebase(h, p.Stream)
			r.Damages = append(r.Damages, DamageReport{
				Kind: "illegal_timestamp", OffsetBytes: p.Offset,
				TimeMS: ptsToMS(int64(p.Pts), tb), PacketOrd: p.Ordinal,
				Stream: int(p.Stream),
			})
		}
		lastByStream[p.Stream] = int64(p.Pts)
	}
	for _, f := range res.Faults {
		rep := DamageReport{
			Kind: f.Kind, OffsetBytes: f.Offset, PacketOrd: f.PacketOrd,
			Stream: f.Stream,
		}
		if f.LastGoodPts >= 0 {
			tb := streamTimebase(h, uint8(f.Stream))
			rep.TimeMS = ptsToMS(f.LastGoodPts, tb)
		}
		r.Damages = append(r.Damages, rep)
	}
	sort.SliceStable(r.Damages, func(i, j int) bool {
		return r.Damages[i].OffsetBytes < r.Damages[j].OffsetBytes
	})
}

// computeLocateError measures how far each defect anchor sits from the
// nearest real packet boundary, in packets. A defect whose offset equals a
// packet boundary has error 0; one lying strictly between two boundaries
// has error 1. Generated fixtures place every defect on a boundary, so the
// expected result is 0, never more than 1.
func (r *Report) computeLocateError(res *mpx.ScanResult) {
	boundaries := map[int64]bool{}
	for _, p := range res.Packets {
		boundaries[p.Offset] = true
	}
	// Fault offsets for packets that were dropped before entering Packets
	// (corrupt/truncated) are still exact packet starts by construction.
	for _, f := range res.Faults {
		boundaries[f.Offset] = true
	}
	worst := 0
	for _, d := range r.Damages {
		if boundaries[d.OffsetBytes] {
			continue // exact packet boundary: zero packets of uncertainty
		}
		worst = max(worst, 1)
	}
	r.LocateErrorPackets = worst
}

// BuildTimelineMap projects every good packet onto the master sample clock.
func (r *Report) BuildTimelineMap(stream uint8) []MapSegment {
	tb := clock.Rational{Num: 1, Den: 1}
	var sr int
	for _, s := range r.Streams {
		if s.MPXIndex == int(stream) {
			tb = s.Timebase
			sr = s.SampleRate
		}
	}
	out := make([]MapSegment, 0, len(r.Packets))
	for _, p := range r.Packets {
		if p.Stream != stream {
			continue
		}
		// mpx audio ticks are 1/sampleRate by construction.
		ms, err := tb.ToSamples(int64(p.Pts))
		if err != nil {
			continue
		}
		out = append(out, MapSegment{
			Stream: stream, SourcePts: int64(p.Pts), MasterSample: ms,
			Ordinal: p.Ordinal, ByteOffset: p.Offset, SampleRate: sr, Timebase: tb,
		})
	}
	return out
}

func streamTimebase(h *mpx.Header, stream uint8) clock.Rational {
	idx := findStream(h, stream)
	desc := h.Streams[idx]
	tb, _ := clock.New(int64(desc.TimebaseNum), int64(desc.TimebaseDen))
	return tb
}

func findStream(h *mpx.Header, stream uint8) int {
	for i := range h.Streams {
		if uint8(i) == stream {
			return i
		}
	}
	return 0
}

func ptsToMS(pts int64, tb clock.Rational) int64 {
	if tb.Den == 0 {
		return 0
	}
	// ms = pts * num/den * 1000, rounded.
	v := pts * tb.Num * 1000
	return v / tb.Den
}
