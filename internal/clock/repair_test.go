package clock

import (
	"testing"

	"archive/internal/model"
)

func pkts(dts []int64, dur int64) []model.PacketRecord {
	out := make([]model.PacketRecord, len(dts))
	for i, d := range dts {
		out[i] = model.PacketRecord{
			AssetID: "t", StreamIndex: 0, PacketIndex: int64(i),
			PTS: d, DTS: d, Duration: dur, Keyframe: i%10 == 0,
		}
	}
	return out
}

// feedAll streams packets through the repairer with the given window.
func feedAll(r *Repairer, pkts []model.PacketRecord) []Window {
	var ws []Window
	for _, p := range pkts {
		if w := r.Add(p); w != nil {
			ws = append(ws, *w)
		}
	}
	if w := r.Flush(); w != nil {
		ws = append(ws, *w)
	}
	return ws
}

func TestWrapUnrolled(t *testing.T) {
	const M = WrapModulus
	// A 32-bit counter starting near the modulus wraps mid-stream.
	raw := []int64{M - 20, M - 10, 0, 10, 20, 30}
	r := NewRepairer("t", 0, 4, false)
	ws := feedAll(r, pkts(raw, 10))
	var got []int64
	wrapEvents := 0
	for _, w := range ws {
		if w.Quarantined {
			t.Fatal("unexpected quarantine")
		}
		for _, p := range w.Packets {
			got = append(got, p.PTS)
		}
		for _, e := range w.Events {
			if e.Code == model.ErrClockWrap {
				wrapEvents++
			}
		}
	}
	want := []int64{M - 20, M - 10, M, M + 10, M + 20, M + 30}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("pts[%d] = %d, want %d", i, got[i], want[i])
		}
	}
	if wrapEvents != 1 {
		t.Fatalf("wrap events = %d, want 1", wrapEvents)
	}
}

func TestAmbiguityQuarantinesWindow(t *testing.T) {
	const M = WrapModulus
	// A jump of exactly half the modulus cannot be assigned a cycle.
	raw := []int64{0, 10, 20, 30, 30 + M/2, 40 + M/2, 50 + M/2, 60 + M/2, 70, 80}
	r := NewRepairer("t", 0, 4, false)
	ws := feedAll(r, pkts(raw, 10))
	if len(ws) != 3 {
		t.Fatalf("windows = %d, want 3", len(ws))
	}
	if ws[0].Quarantined {
		t.Fatal("first window must not be quarantined")
	}
	if !ws[1].Quarantined {
		t.Fatal("window with half-modulus jump must be quarantined")
	}
	// Quarantined window keeps raw packets for audit; no fabricated time.
	if ws[1].Packets[0].PTS != 30+M/2 {
		t.Fatalf("quarantined pts modified: %d", ws[1].Packets[0].PTS)
	}
	// The window after re-anchors instead of continuing the broken cycle.
	if ws[2].Quarantined {
		t.Fatal("window after quarantine should re-anchor cleanly")
	}
	found := false
	for _, e := range ws[1].Events {
		if e.Code == model.ErrClockWrapAmbig && e.Recoverable {
			found = true
		}
	}
	if !found {
		t.Fatal("missing recoverable ambiguity error record")
	}
}

func TestDriftEstimatedAndCorrected(t *testing.T) {
	// A clean 24-tick window establishes the baseline; the following
	// window is uniformly stretched by 25/24 and must be corrected back.
	clean := pkts([]int64{0, 24, 48, 72}, 24)
	stretched := pkts([]int64{96, 121, 146, 171}, 25)
	r := NewRepairer("t", 0, 4, true)
	w1 := feedAll(r, clean)
	w2 := feedAll(r, stretched)
	if len(w1) != 1 || len(w2) != 1 {
		t.Fatalf("windows: %d/%d", len(w1), len(w2))
	}
	driftFound := false
	for _, e := range w2[0].Events {
		if e.Code == model.ErrClockDrift {
			driftFound = true
		}
	}
	if !driftFound {
		t.Fatal("drift event not recorded")
	}
	// After correction the stretched window returns to ~24 tick spacing.
	got := w2[0].Packets[1].PTS - w2[0].Packets[0].PTS
	if got < 23 || got > 25 {
		t.Fatalf("corrected spacing = %d, want ~24", got)
	}
}

func TestVFRDurationsPreserved(t *testing.T) {
	// VFR: alternating 24/48 tick durations must survive untouched and
	// must not be misread as drift.
	dts := []int64{0, 24, 72, 96, 144, 168, 216, 240}
	durs := []int64{24, 48, 24, 48, 24, 48, 24, 48}
	in := pkts(dts, 0)
	for i := range in {
		in[i].Duration = durs[i]
	}
	r := NewRepairer("t", 0, 4, true)
	ws := feedAll(r, in)
	for _, w := range ws {
		for _, e := range w.Events {
			if e.Code == model.ErrClockDrift {
				t.Fatalf("VFR misread as drift: %s", e.Detail)
			}
		}
		for i, p := range w.Packets {
			if p.Duration != durs[int(p.PacketIndex)] {
				t.Fatalf("window packet %d duration changed", i)
			}
		}
	}
}

func TestDecodeOrderValidated(t *testing.T) {
	// B-frame style: PTS reordered, DTS monotonic — valid after repair.
	type pair struct{ pts, dts int64 }
	seq := []pair{{48, 0}, {24, 24}, {0, 48}, {72, 72}, {120, 96}, {96, 120}}
	in := make([]model.PacketRecord, len(seq))
	for i, s := range seq {
		in[i] = model.PacketRecord{AssetID: "t", PacketIndex: int64(i),
			PTS: s.pts, DTS: s.dts, Duration: 24}
	}
	r := NewRepairer("t", 0, 3, false)
	for _, w := range feedAll(r, in) {
		for _, e := range w.Events {
			if e.Code == model.ErrClockOrder {
				t.Fatalf("false decode-order error: %s", e.Detail)
			}
		}
	}
}

func TestApprox(t *testing.T) {
	r := Approx(model.Rational{Num: 104, Den: 100}, 1000)
	if r.Num != 26 || r.Den != 25 {
		t.Fatalf("Approx(1.04) = %d/%d", r.Num, r.Den)
	}
	r = Approx(model.Rational{Num: 33157, Den: 32768}, 1000)
	if f := Float(r); f < 1.011 || f > 1.012 {
		t.Fatalf("Approx drift = %d/%d (%f)", r.Num, r.Den, f)
	}
}
