package align

import (
	"testing"

	"metaaudit/internal/fanout"
	"metaaudit/internal/fault"
	"metaaudit/internal/metadata"
)

func runOf(variant string, statuses []string, durTicks int64) fanout.VariantRun {
	run := fanout.VariantRun{VariantID: variant, Name: variant}
	for seq, st := range statuses {
		run.Results = append(run.Results, metadata.SegmentResult{
			Variant:       variant,
			Seq:           int64(seq),
			Status:        st,
			Reason:        "test",
			DurationTicks: durTicks,
		})
	}
	return run
}

func TestAlignedBoundariesSkewZero(t *testing.T) {
	var fl fault.Log
	runs := []fanout.VariantRun{
		runOf("v0", []string{"ok", "ok", "ok"}, 180000),
		runOf("v1", []string{"ok", "ok", "ok"}, 180000),
	}
	a := Align(runs, &fl)
	if a.Blocking || a.MaxSkew != 0 {
		t.Fatalf("aligned timeline reported skew=%d blocking=%v", a.MaxSkew, a.Blocking)
	}
	if len(a.Seqs) != 3 || a.Seqs[2] != 2 {
		t.Fatalf("seqs wrong: %v", a.Seqs)
	}
	b2 := a.BoundaryAt(2)
	for _, b := range b2 {
		if b.EndTick != 540000 || b.StartTick != 360000 {
			t.Fatalf("boundary wrong: %+v", b)
		}
	}
}

func TestOneTickSkewAllowedTwoTicksBlocks(t *testing.T) {
	// One tick difference: tolerated.
	var fl fault.Log
	runs := []fanout.VariantRun{
		runOf("v0", []string{"ok"}, 180000),
		runOf("v1", []string{"ok"}, 180001),
	}
	a := Align(runs, &fl)
	if a.Blocking || fl.HasCode(fault.CodeBoundarySkew) {
		t.Fatal("1-tick skew must be tolerated")
	}

	// Two ticks: blocking fault and publication stop.
	fl = fault.Log{}
	runs = []fanout.VariantRun{
		runOf("v0", []string{"ok"}, 180000),
		runOf("v1", []string{"ok"}, 180002),
	}
	a = Align(runs, &fl)
	if !a.Blocking || a.MaxSkew != 2 {
		t.Fatalf("2-tick skew must block: skew=%d blocking=%v", a.MaxSkew, a.Blocking)
	}
	blocking := fl.Blocking()
	if len(blocking) != 1 || blocking[0].Code != fault.CodeBoundarySkew || blocking[0].Seq != 0 {
		t.Fatalf("blocking record wrong: %+v", blocking)
	}
}

func TestGapKeepsNominalSlotAndTraces(t *testing.T) {
	var fl fault.Log
	// v0: ok, ok, ok ; v1: ok, skipped(gap), ok — same durations so the
	// gap must not shift v1's later boundaries.
	runs := []fanout.VariantRun{
		runOf("v0", []string{"ok", "ok", "ok"}, 180000),
		runOf("v1", []string{"ok", "skipped", "ok"}, 180000),
	}
	gap := fl.Add(fault.Record{
		Code: fault.CodeIndexGap, Severity: fault.SeverityRecovered,
		Variant: "v1", Seq: 1, ByteOffset: -1, Ticks: -1, Stage: "source",
		Msg: "index page missing",
	})
	a := Align(runs, &fl)
	if a.Blocking {
		t.Fatal("gap with equal nominal durations must not block")
	}
	for _, b := range a.BoundaryAt(2) {
		if b.EndTick != 540000 {
			t.Fatalf("gap shifted later boundary for %s: %d", b.Variant, b.EndTick)
		}
	}
	gapB := a.BoundaryAt(1)
	if len(gapB) != 2 || gapB[1].Present {
		t.Fatalf("gap placeholder lost: %+v", gapB)
	}
	rec := fl.Snapshot()[0]
	if rec.ID != gap.ID || len(rec.Trace) != 1 || rec.Trace[0].Stage != "align" {
		t.Fatalf("cross-module trace missing: %+v", rec)
	}
}

func TestPTSResetTracedAcrossModules(t *testing.T) {
	var fl fault.Log
	fl.Add(fault.Record{
		Code: fault.CodePTSReset, Severity: fault.SeverityQuarantined,
		Variant: "v0", Seq: 2, ByteOffset: 40, Ticks: 100, Stage: "metadata",
		Msg: "backwards",
	})
	runs := []fanout.VariantRun{
		runOf("v0", []string{"ok", "ok", "quarantined"}, 180000),
		runOf("v1", []string{"ok", "ok", "ok"}, 180000),
	}
	Align(runs, &fl)
	rec := fl.Snapshot()[0]
	if len(rec.Trace) != 1 || rec.Trace[0].Stage != "align" {
		t.Fatalf("pts-reset not traceable into align: %+v", rec.Trace)
	}
}
