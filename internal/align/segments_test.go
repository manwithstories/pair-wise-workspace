package align

import (
	"errors"
	"testing"

	"mediasync/internal/model"
	"mediasync/internal/timebase"
)

func TestBuildPerfectlyAligned(t *testing.T) {
	rs := []Rendition{
		{Name: "low", Boundaries: []int64{0, 90000, 180000, 270000}},
		{Name: "mid", Boundaries: []int64{0, 90000, 180000, 270000}},
		{Name: "hi", Boundaries: []int64{0, 90000, 180000, 270000}},
	}
	plan, err := Build(rs)
	if err != nil {
		t.Fatal(err)
	}
	if plan.MaxSkew.MaxTicks != 0 {
		t.Fatalf("max skew %d, want 0", plan.MaxSkew.MaxTicks)
	}
	if len(plan.Segments) != 3 {
		t.Fatalf("segments %d", len(plan.Segments))
	}
	for i, s := range plan.Segments {
		if s.Index != i || s.StartTick != int64(i)*90000 || s.EndTick != int64(i+1)*90000 {
			t.Fatalf("segment %d malformed: %+v", i, s)
		}
	}
}

func TestBuildWithinOneTick(t *testing.T) {
	rs := []Rendition{
		{Name: "low", Boundaries: []int64{0, 90000, 180000}},
		{Name: "mid", Boundaries: []int64{0, 90001, 179999}},
		{Name: "hi", Boundaries: []int64{0, 90000, 180000}},
	}
	plan, err := Build(rs)
	if err != nil {
		t.Fatalf("one-tick skew must be accepted: %v", err)
	}
	if plan.MaxSkew.MaxTicks != 1 {
		t.Fatalf("max skew %d, want 1", plan.MaxSkew.MaxTicks)
	}
	// Median of {90000,90001,90000} is 90000.
	if plan.Segments[0].StartTick != 0 || plan.Segments[0].EndTick != 90000 {
		t.Fatalf("consensus boundary wrong: %+v", plan.Segments[0])
	}
}

func TestBuildRejectsTwoTickSkew(t *testing.T) {
	rs := []Rendition{
		{Name: "low", Boundaries: []int64{0, 90000, 180000}},
		{Name: "mid", Boundaries: []int64{0, 90002, 180000}},
	}
	_, err := Build(rs)
	var me *model.Error
	if !errors.As(err, &me) || me.Code != model.ErrCodeAlignment {
		t.Fatalf("got %v", err)
	}
	if me.ExitCode() != 4 {
		t.Fatalf("exit %d, want 4", me.ExitCode())
	}
	if !contains(me.Error(), "low") || !contains(me.Error(), "mid") {
		t.Fatalf("error must name both tracks: %v", me)
	}
	if !contains(me.Error(), "boundary[1]") {
		t.Fatalf("error must name boundary index: %v", me)
	}
}

func TestBuildRejectsMismatchedCounts(t *testing.T) {
	rs := []Rendition{
		{Name: "low", Boundaries: []int64{0, 1}},
		{Name: "mid", Boundaries: []int64{0, 1, 2}},
	}
	if _, err := Build(rs); err == nil {
		t.Fatal("boundary count mismatch must fail")
	}
	if _, err := Build(nil); err == nil {
		t.Fatal("empty renditions must fail")
	}
	if _, err := Build([]Rendition{{Name: "x"}}); err == nil {
		t.Fatal("empty boundaries must fail")
	}
}

func TestBoundariesFromEvents(t *testing.T) {
	events := []model.Event{
		{StartTick: 0, EndTick: timebase.TicksPerSecond},
		{StartTick: timebase.TicksPerSecond, EndTick: 3 * timebase.TicksPerSecond},
	}
	bounds, end := BoundariesFromEvents(events, 3)
	if end != 3*timebase.TicksPerSecond {
		t.Fatalf("end %d", end)
	}
	if len(bounds) != 4 || bounds[0] != 0 || bounds[3] != end {
		t.Fatalf("bounds %v", bounds)
	}
	// Strictly monotonic and pinned at both ends.
	for i := 1; i < len(bounds); i++ {
		if bounds[i] <= bounds[i-1] {
			t.Fatalf("boundaries not monotonic: %v", bounds)
		}
	}
	// Empty input stays safe.
	b, e := BoundariesFromEvents(nil, 5)
	if e != 0 || len(b) != 1 || b[0] != 0 {
		t.Fatalf("empty: %v %d", b, e)
	}
}

func TestBoundaryPlanDrivesRenditions(t *testing.T) {
	// Same plan applied to three renditions yields zero skew end to end.
	events := []model.Event{{StartTick: 0, EndTick: 60 * timebase.TicksPerSecond}}
	base, _ := BoundariesFromEvents(events, 60)
	rs := make([]Rendition, 3)
	for i := range rs {
		rs[i] = Rendition{Name: string(rune('a' + i)), Boundaries: append([]int64(nil), base...)}
	}
	plan, err := Build(rs)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Segments) != 60 || plan.MaxSkew.MaxTicks != 0 {
		t.Fatalf("plan %+v", plan)
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (indexOf(haystack, needle) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
