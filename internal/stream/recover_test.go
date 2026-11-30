package stream

import (
	"bytes"
	"context"
	"testing"
)

func planUnits(n, size int) []Unit {
	units := make([]Unit, n)
	for i := range units {
		units[i] = Unit{Number: i + 1, Offset: uint64(i * size), Size: uint32(size), TrackID: 1}
	}
	return units
}

func TestTransportPlanDeterministic(t *testing.T) {
	units := planUnits(500, 100)
	plan := TransportPlan{Seed: 42, LossPPM: 10_000, Duplicates: 1, ReorderPPM: 5_000}
	a := plan.Simulate(units)
	b := plan.Simulate(units)
	if a.Lost != b.Lost || a.Recovered != b.Recovered || a.DroppedPrimary != b.DroppedPrimary {
		t.Fatalf("plan not deterministic: %+v vs %+v", a, b)
	}
	for i := range a.Records {
		if a.Records[i] != b.Records[i] {
			t.Fatalf("record %d differs", i)
		}
	}
}

func TestTransportPlanNoLossHasFullRate(t *testing.T) {
	units := planUnits(100, 50)
	plan := TransportPlan{Seed: 1}
	rep := plan.Simulate(units)
	if rep.Lost != 0 || rep.DroppedPrimary != 0 {
		t.Fatalf("clean plan produced loss: %+v", rep)
	}
	_, _, defined := rep.Rate()
	if defined {
		t.Fatal("rate should be undefined when nothing dropped")
	}
	if rep.Percent() != 10000 {
		t.Fatalf("percent = %d", rep.Percent())
	}
}

func TestTransportPlanRecoveryRate(t *testing.T) {
	// 1% loss on the primary, but every unit has two copies. Almost every
	// primary drop should be recovered by the duplicate.
	units := planUnits(10_000, 100)
	plan := TransportPlan{Seed: 42, LossPPM: 10_000, Duplicates: 1}
	rep := plan.Simulate(units)
	if rep.DroppedPrimary == 0 {
		t.Fatal("expected some primary drops at 1% loss")
	}
	if rep.Percent() < 9500 {
		t.Fatalf("recovery percent = %d, want >= 95%%", rep.Percent())
	}
	if rep.Lost > rep.DroppedPrimary/10 {
		t.Fatalf("unexpectedly many unrecoverable units: lost=%d dropped=%d", rep.Lost, rep.DroppedPrimary)
	}
}

func TestTransportPlanWithoutDuplicatesLosesMore(t *testing.T) {
	units := planUnits(5000, 100)
	withDup := TransportPlan{Seed: 7, LossPPM: 20_000, Duplicates: 1}.Simulate(units)
	noDup := TransportPlan{Seed: 7, LossPPM: 20_000}.Simulate(units)
	if noDup.Lost <= withDup.Lost {
		t.Fatalf("duplicates should reduce loss: noDup=%d withDup=%d", noDup.Lost, withDup.Lost)
	}
}

func TestTransportPlanTruncate(t *testing.T) {
	units := planUnits(100, 100) // last unit offset 9900
	plan := TransportPlan{Seed: 3, TruncateAt: 5000}
	rep := plan.Simulate(units)
	// Units starting at or after 5000 are unrecoverable, including the one
	// straddling the cut.
	wantLost := 50
	if rep.Lost != wantLost {
		t.Fatalf("lost = %d, want %d", rep.Lost, wantLost)
	}
	if len(rep.CorruptRanges) == 0 {
		t.Fatal("expected corrupt ranges")
	}
	for _, r := range rep.CorruptRanges {
		if r.End > 10_000+1 && r.Start < 5000 {
			t.Fatalf("corrupt range %v should only cover the tail", r)
		}
	}
}

func TestTransportPlanReorder(t *testing.T) {
	units := planUnits(1000, 64)
	plan := TransportPlan{Seed: 11, ReorderPPM: 500_000, Duplicates: 1}
	rep := plan.Simulate(units)
	if rep.Reordered == 0 {
		t.Fatal("expected reorder events at 50%")
	}
	// Reordered units still deliver their data from copy 1.
	for _, rec := range rep.Records {
		if rec.Reordered && rec.Lost {
			t.Fatalf("reordered unit %d should still be deliverable", rec.Number)
		}
	}
}

func TestByteSourceServesTruth(t *testing.T) {
	data := bytes.Repeat([]byte{0xAB}, 400)
	units := planUnits(4, 100)
	src := &ByteSource{Data: data, Units: units, Plan: TransportPlan{Seed: 2}}
	body, err := src.Fetch(context.Background(), units[2], 0)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, data[200:300]) {
		t.Fatal("source did not return the unit's true bytes")
	}
}

func TestByteSourceUnitedWithReader(t *testing.T) {
	data := bytes.Repeat([]byte{0x5A}, 4000)
	units := planUnits(40, 100)
	src := &ByteSource{Data: data, Units: units, Plan: TransportPlan{Seed: 42, LossPPM: 1_000, Duplicates: 1}}
	var delivered int
	sink := SinkFunc(func(ctx context.Context, u Unit, b []byte) error {
		delivered++
		return nil
	})
	r, _ := NewReader(src, units, sink, Options{BufferBytes: 512})
	stats, losses, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.PacketsRead+stats.PacketsLost != 40 {
		t.Fatalf("read+lost = %d", stats.PacketsRead+stats.PacketsLost)
	}
	if int(stats.PacketsLost) != len(losses) {
		t.Fatalf("lost stat %d disagrees with %d gap faults", stats.PacketsLost, len(losses))
	}
	if stats.PeakBufferBytes > 512 {
		t.Fatalf("peak %d above window", stats.PeakBufferBytes)
	}
	if delivered != int(stats.PacketsRead) {
		t.Fatalf("delivered %d, stat %d", delivered, stats.PacketsRead)
	}
}

func TestResumeFromAfterInterruption(t *testing.T) {
	src := &mapSource{bodies: map[int][][]byte{}}
	units := planUnits(10, 16)
	for _, u := range units {
		src.bodies[u.Number] = [][]byte{bytes.Repeat([]byte{1}, 16)}
	}
	var first []int
	stop := 4
	sink := SinkFunc(func(ctx context.Context, u Unit, b []byte) error {
		if u.Number == stop {
			// A failed write is not accepted; the unit stays unconfirmed.
			return context.Canceled
		}
		first = append(first, u.Number)
		return nil
	})
	r, _ := NewReader(src, units, sink, Options{BufferBytes: 64})
	_, _, err := r.Run(context.Background())
	if err != ErrCanceled {
		t.Fatalf("want ErrCanceled, got %v", err)
	}
	frontier := r.Frontier()
	if frontier != stop-1 {
		t.Fatalf("frontier = %d, want %d", frontier, stop-1)
	}
	hint := ResumeFrom(r.Stats(), frontier, "canceled")
	rest := UnitsAfter(units, hint.AfterUnit)
	if len(rest) != 10-stop+1 {
		t.Fatalf("resume units = %d", len(rest))
	}
	var second []int
	sink2 := SinkFunc(func(ctx context.Context, u Unit, b []byte) error {
		second = append(second, u.Number)
		return nil
	})
	r2, _ := NewReader(src, units, sink2, Options{BufferBytes: 64, ResumeFrom: hint.AfterUnit})
	if _, _, err := r2.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(second) != 10-stop+1 {
		t.Fatalf("resumed %v", second)
	}
	if second[0] != stop {
		t.Fatalf("resume should replay the unconfirmed unit %d, got %d", stop, second[0])
	}
	// No unit is delivered twice across the two runs.
	seen := map[int]bool{}
	for _, n := range append(first, second...) {
		if seen[n] {
			t.Fatalf("unit %d delivered twice", n)
		}
		seen[n] = true
	}
}
