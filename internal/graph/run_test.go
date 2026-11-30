package graph

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustPlan(t *testing.T, nodes []Node) *Plan {
	t.Helper()
	p, err := New(nodes)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlanTopoOrder(t *testing.T) {
	p := mustPlan(t, []Node{
		{ID: "demux", Depends: []string{"clock"}},
		{ID: "clock"},
		{ID: "subtitles"},
		{ID: "remux", Depends: []string{"demux", "subtitles", "clock"}},
		{ID: "manifest", Depends: []string{"remux"}},
	})
	order := p.Order()
	pos := map[string]int{}
	for i, id := range order {
		pos[id] = i
	}
	for _, n := range []Node{
		{ID: "demux", Depends: []string{"clock"}},
		{ID: "remux", Depends: []string{"demux", "subtitles", "clock"}},
		{ID: "manifest", Depends: []string{"remux"}},
	} {
		for _, d := range n.Depends {
			if pos[d] > pos[n.ID] {
				t.Fatalf("%s scheduled before dependency %s: %v", n.ID, d, order)
			}
		}
	}
	// Deterministic: same input, same order.
	p2 := mustPlan(t, []Node{
		{ID: "manifest", Depends: []string{"remux"}},
		{ID: "remux", Depends: []string{"demux", "subtitles", "clock"}},
		{ID: "clock"},
		{ID: "subtitles"},
		{ID: "demux", Depends: []string{"clock"}},
	})
	if strings.Join(p.Order(), ",") != strings.Join(p2.Order(), ",") {
		t.Fatalf("order not deterministic: %v vs %v", p.Order(), p2.Order())
	}
}

func TestPlanRejectsCyclesAndBadDeps(t *testing.T) {
	if _, err := New([]Node{{ID: "a", Depends: []string{"b"}}, {ID: "b", Depends: []string{"a"}}}); err == nil {
		t.Fatal("expected cycle error")
	}
	if _, err := New([]Node{{ID: "a", Depends: []string{"missing"}}}); err == nil || !strings.Contains(err.Error(), "missing dependency") {
		t.Fatalf("want missing dependency error, got %v", err)
	}
	if _, err := New([]Node{{ID: "a", Depends: []string{"a"}}}); err == nil {
		t.Fatal("expected self-dependency error")
	}
	if _, err := New([]Node{{ID: "a"}, {ID: "a"}}); err == nil {
		t.Fatal("expected duplicate id error")
	}
}

func TestTransitiveDependents(t *testing.T) {
	p := mustPlan(t, []Node{
		{ID: "a"}, {ID: "b", Depends: []string{"a"}},
		{ID: "c", Depends: []string{"b"}}, {ID: "d", Depends: []string{"a"}},
		{ID: "e"},
	})
	got := strings.Join(p.DependentsTransitive("a"), ",")
	if got != "b,c,d" {
		t.Fatalf("transitive dependents = %s", got)
	}
	if len(p.DependentsTransitive("e")) != 0 {
		t.Fatal("leaf has dependents")
	}
}

func TestRunnerSuccessConcurrent(t *testing.T) {
	p := mustPlan(t, []Node{
		{ID: "clock"}, {ID: "demux", Depends: []string{"clock"}},
		{ID: "subs", Depends: []string{"clock"}}, {ID: "remux", Depends: []string{"demux", "subs"}},
	})
	var mu sync.Mutex
	ran := map[string]bool{}
	mk := func(id string) Task {
		return func(ctx context.Context) error {
			mu.Lock()
			ran[id] = true
			mu.Unlock()
			return nil
		}
	}
	tasks := map[string]Task{}
	for _, id := range []string{"clock", "demux", "subs", "remux"} {
		tasks[id] = mk(id)
	}
	rn := &Runner{Plan: p, Tasks: tasks, Concurrency: 4}
	rep := rn.Run(context.Background())
	if !rep.Succeeded() {
		t.Fatalf("run failed: %v", rep.Err())
	}
	for _, id := range []string{"clock", "demux", "subs", "remux"} {
		if !ran[id] {
			t.Fatalf("node %s did not run", id)
		}
	}
	if rep.Results["remux"].Status != StatusOK {
		t.Fatalf("remux status %s", rep.Results["remux"].Status)
	}
}

func TestRunnerRetryWithBackoff(t *testing.T) {
	p := mustPlan(t, []Node{{ID: "flaky", MaxTries: 3}})
	attempts := 0
	var sleeps []time.Duration
	var mu sync.Mutex
	rn := &Runner{
		Plan:        p,
		Concurrency: 1,
		BackoffBase: 10 * time.Millisecond,
		Sleep: func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			sleeps = append(sleeps, d)
			mu.Unlock()
			return nil
		},
		Tasks: map[string]Task{"flaky": func(ctx context.Context) error {
			attempts++
			if attempts < 3 {
				return errors.New("transient")
			}
			return nil
		}},
	}
	rep := rn.Run(context.Background())
	if !rep.Succeeded() {
		t.Fatalf("expected success after retries: %v", rep.Err())
	}
	res := rep.Results["flaky"]
	if res.Attempts != 3 {
		t.Fatalf("attempts = %d", res.Attempts)
	}
	if rep.Retries != 2 {
		t.Fatalf("retries = %d", rep.Retries)
	}
	want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}
	if len(sleeps) != 2 || sleeps[0] != want[0] || sleeps[1] != want[1] {
		t.Fatalf("backoff = %v, want %v", sleeps, want)
	}
}

func TestRunnerBackoffCap(t *testing.T) {
	p := mustPlan(t, []Node{{ID: "x", MaxTries: 5}})
	var sleeps []time.Duration
	rn := &Runner{
		Plan: p, BackoffBase: 100 * time.Millisecond, BackoffMax: 250 * time.Millisecond,
		Sleep: func(ctx context.Context, d time.Duration) error { sleeps = append(sleeps, d); return nil },
		Tasks: map[string]Task{"x": func(ctx context.Context) error { return errors.New("no") }},
	}
	rep := rn.Run(context.Background())
	if rep.Results["x"].Status != StatusFailed {
		t.Fatalf("status = %s", rep.Results["x"].Status)
	}
	for _, d := range sleeps {
		if d > 250*time.Millisecond {
			t.Fatalf("backoff exceeded cap: %v", d)
		}
	}
}

func TestRunnerBlockedDependencyReporting(t *testing.T) {
	p := mustPlan(t, []Node{
		{ID: "clock"},
		{ID: "demux", Depends: []string{"clock"}, MaxTries: 1},
		{ID: "remux", Depends: []string{"demux"}},
		{ID: "manifest", Depends: []string{"remux"}},
		{ID: "subtitles", Depends: []string{"clock"}},
	})
	ran := map[string]bool{}
	var ranMu sync.Mutex
	mark := func(id string) Task {
		return func(ctx context.Context) error {
			ranMu.Lock()
			ran[id] = true
			ranMu.Unlock()
			return nil
		}
	}
	rn := &Runner{
		Plan: p, Concurrency: 2, BackoffBase: time.Microsecond,
		Sleep: func(ctx context.Context, d time.Duration) error { return nil },
		Tasks: map[string]Task{
			"clock": mark("clock"),
			"demux": func(ctx context.Context) error {
				ranMu.Lock()
				ran["demux"] = true
				ranMu.Unlock()
				return errors.New("corrupt TS")
			},
			"remux":     mark("remux"),
			"manifest":  mark("manifest"),
			"subtitles": mark("subtitles"),
		},
	}
	rep := rn.Run(context.Background())
	if rep.Succeeded() {
		t.Fatal("expected failure")
	}
	if rep.FirstBlocked != "demux" {
		t.Fatalf("first blocked = %q", rep.FirstBlocked)
	}
	ranMu.Lock()
	defer ranMu.Unlock()
	if ran["remux"] || ran["manifest"] {
		t.Fatalf("downstream nodes executed: %v", ran)
	}
	if !ran["subtitles"] {
		t.Fatal("independent branch should still run")
	}
	if got := strings.Join(rep.BlockedDownstream, ","); got != "remux,manifest" {
		t.Fatalf("blocked downstream = %s", got)
	}
	res := rep.Results["remux"]
	if res.Status != StatusBlocked {
		t.Fatalf("remux status = %s", res.Status)
	}
	if len(res.BlockedBy) != 1 || res.BlockedBy[0] != "demux" {
		t.Fatalf("remux blocked by %v", res.BlockedBy)
	}
	if rep.Results["demux"].Err == nil {
		t.Fatal("failed node must carry its error")
	}
}

func TestRunnerRepeatedRunStable(t *testing.T) {
	p := mustPlan(t, []Node{{ID: "a"}, {ID: "b", Depends: []string{"a"}}})
	var clocks []time.Time
	var clockMu sync.Mutex
	rn := func() *Runner {
		return &Runner{
			Plan: p, Concurrency: 2,
			Tasks: map[string]Task{
				"a": func(ctx context.Context) error { return nil },
				"b": func(ctx context.Context) error {
					clockMu.Lock()
					clocks = append(clocks, time.Now())
					clockMu.Unlock()
					return nil
				},
			},
		}
	}
	for i := 0; i < 3; i++ {
		rep := rn().Run(context.Background())
		if !rep.Succeeded() {
			t.Fatalf("run %d failed", i)
		}
	}
	// Ordering invariant: b always after a; here we assert both ran 3 times.
	if len(clocks) != 3 {
		t.Fatalf("b ran %d times", len(clocks))
	}
	var _ = clocks
}

func TestRunnerRespectsContextCancel(t *testing.T) {
	p := mustPlan(t, []Node{{ID: "a"}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rn := &Runner{Plan: p, Tasks: map[string]Task{"a": func(ctx context.Context) error {
		return ctx.Err()
	}}}
	rep := rn.Run(ctx)
	if rep.Succeeded() {
		t.Fatal("expected cancellation failure")
	}
}

func TestPlanString(t *testing.T) {
	p := mustPlan(t, []Node{{ID: "a"}, {ID: "b", Depends: []string{"a"}}})
	s := p.String()
	if !strings.Contains(s, "b <- [a]") {
		t.Fatalf("plan string = %q", s)
	}
}
