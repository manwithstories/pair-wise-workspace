package repair

import (
	"math"
	"strings"
	"testing"

	"mediarc/internal/media"
	"mediarc/internal/scan"
)

func videoTrack(id uint32, samples []media.Sample) media.Track {
	return media.Track{ID: id, Handler: "vide", Timescale: 90000, Samples: samples}
}

func hasFault(sc *scan.Result, code media.FaultCode) bool {
	for _, g := range sc.Faults.All() {
		if g.Code == code {
			return true
		}
	}
	return false
}

func TestCycleReportedWithTracksAndEdges(t *testing.T) {
	sc := &scan.Result{Faults: media.NewFaultList()}
	sc.Tracks = []media.Track{
		{ID: 1, Handler: "vide", Timescale: 90000, DependsOn: []uint32{2}},
		{ID: 2, Handler: "meta", Timescale: 1000, DependsOn: []uint32{1}},
	}
	tl, err := Solve(sc)
	if err == nil {
		t.Fatal("expected cycle error")
	}
	ce, ok := err.(*media.CycleError)
	if !ok {
		t.Fatalf("want CycleError, got %T", err)
	}
	if len(ce.Tracks) != 2 || len(ce.Edges) != 2 {
		t.Fatalf("cycle must name tracks and edges: %v", ce)
	}
	msg := ce.Error()
	for _, want := range []string{"track=1", "track=2", "1->2", "2->1"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("cycle message %q missing %q", msg, want)
		}
	}
	if tl != nil {
		t.Fatal("no partial timeline may be returned on a cycle")
	}
	if !hasFault(sc, media.FaultGraphCycle) {
		t.Fatal("cycle must be recorded in the fault list")
	}
}

func TestDependencyOrderAndRescale(t *testing.T) {
	sc := &scan.Result{Faults: media.NewFaultList()}
	sc.Tracks = []media.Track{
		videoTrack(1, []media.Sample{{Index: 0, DTS: 3000, Duration: 3000, Sync: true, HasIDR: true}}),
		{ID: 2, Handler: "sbtl", Timescale: 1000, DependsOn: []uint32{1},
			Samples: []media.Sample{{Index: 0, DTS: 500, Duration: 40}}},
	}
	tl, err := Solve(sc)
	if err != nil {
		t.Fatal(err)
	}
	if len(tl.Events) != 1 || !tl.Events[0].Located {
		t.Fatalf("subtitle event not located: %+v", tl.Events)
	}
	// 500 ticks at 1000Hz = 0.5s = 5e8 global ticks.
	if tl.Events[0].Tick != 500_000_000 {
		t.Fatalf("bad rescale: %d", tl.Events[0].Tick)
	}
	if len(tl.Keyframes) != 1 || tl.Keyframes[0].Tick != 33_333_333 {
		t.Fatalf("bad keyframe: %+v", tl.Keyframes)
	}
}

func TestTimescaleOverflowMarkedNotFabricated(t *testing.T) {
	sc := &scan.Result{Faults: media.NewFaultList()}
	sc.Tracks = []media.Track{
		{ID: 2, Handler: "sbtl", Timescale: 90000,
			Samples: []media.Sample{{Index: 0, DTS: math.MaxInt64 / 2, Duration: 1}}},
	}
	tl, err := Solve(sc)
	if err != nil {
		t.Fatal(err)
	}
	if !hasFault(sc, media.FaultTimescaleOverflow) {
		t.Fatal("overflow must be recorded as F1007")
	}
	if len(tl.Events) != 1 || tl.Events[0].Located {
		t.Fatalf("overflowing event must stay unlocated: %+v", tl.Events)
	}
}

func TestAmbiguousEmsgV0Unlocated(t *testing.T) {
	sc := &scan.Result{Faults: media.NewFaultList()}
	sc.Tracks = []media.Track{
		videoTrack(1, []media.Sample{{Index: 0, DTS: 0, Duration: 3000, Sync: true, HasIDR: true}}),
	}
	sc.Emsgs = []scan.Emsg{{Version: 0, PresentationTime: 100, Timescale: 90000}}
	tl, err := Solve(sc)
	if err != nil {
		t.Fatal(err)
	}
	if !hasFault(sc, media.FaultAmbiguousTime) {
		t.Fatal("emsg v0 must be recorded as F1008")
	}
	var found bool
	for _, e := range tl.Events {
		if e.Kind == media.EventEmsg {
			found = true
			if e.Located {
				t.Fatal("ambiguous emsg must not get a fabricated time")
			}
		}
	}
	if !found {
		t.Fatal("unlocated emsg must still be listed")
	}
}

func TestEmsgOutOfRange(t *testing.T) {
	sc := &scan.Result{Faults: media.NewFaultList()}
	sc.Tracks = []media.Track{
		videoTrack(1, []media.Sample{{Index: 0, DTS: 0, Duration: 3000, Sync: true, HasIDR: true}}),
	}
	sc.Emsgs = []scan.Emsg{{Version: 1, PresentationTime: 90000 * 3600, Timescale: 90000}}
	if _, err := Solve(sc); err != nil {
		t.Fatal(err)
	}
	if !hasFault(sc, media.FaultEmsgOutOfRange) {
		t.Fatal("out-of-range emsg must be recorded as F1006")
	}
}

func TestMissingSyncIndexRecoveredFromFlags(t *testing.T) {
	sc := &scan.Result{Faults: media.NewFaultList()}
	sc.Tracks = []media.Track{
		videoTrack(1, []media.Sample{
			{Index: 0, DTS: 0, Duration: 3000, Sync: true, HasIDR: true},
			{Index: 1, DTS: 3000, Duration: 3000},
		}),
	}
	sc.Faults.Add(media.FaultMissingSyncIndex, 1, -1, -1, -1, "no stss/sidx")
	tl, err := Solve(sc)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Faults.Count(media.GapRecovered) != 1 {
		t.Fatal("missing-index gap must be marked recovered")
	}
	if len(tl.Keyframes) != 1 || tl.Keyframes[0].Tick != 0 {
		t.Fatalf("bad rebuilt keyframes: %+v", tl.Keyframes)
	}
}

func TestKeyframeConflictReported(t *testing.T) {
	sc := &scan.Result{Faults: media.NewFaultList()}
	sc.Tracks = []media.Track{
		{ID: 1, Handler: "vide", Timescale: 90000, StssPresent: true, Stss: []int{0},
			Samples: []media.Sample{
				{Index: 0, DTS: 0, Duration: 3000, Sync: true}, // sync but no IDR
			}},
	}
	tl, err := Solve(sc)
	if err != nil {
		t.Fatal(err)
	}
	if !hasFault(sc, media.FaultKeyframeConflict) {
		t.Fatal("sync/IDR conflict must be recorded as F1010")
	}
	if len(tl.Keyframes) != 0 {
		t.Fatalf("conflicting candidate must not become a keyframe: %+v", tl.Keyframes)
	}
}

func TestUnresolvedGapPropagates(t *testing.T) {
	sc := &scan.Result{Faults: media.NewFaultList()}
	sc.Tracks = []media.Track{
		videoTrack(1, []media.Sample{{Index: 0, DTS: 0, Duration: 3000, Sync: true, HasIDR: true}}),
	}
	idx := sc.Faults.Add(media.FaultMdatTailTruncated, 1, 3, 1000, 500, "tail lost")
	tl, err := Solve(sc)
	if err != nil {
		t.Fatal(err)
	}
	g := tl.Faults.All()[idx]
	if g.State != media.GapUnresolved || g.ID != "G001" || g.Code != media.FaultMdatTailTruncated {
		t.Fatalf("gap must keep its number and become unresolved: %+v", g)
	}
}
