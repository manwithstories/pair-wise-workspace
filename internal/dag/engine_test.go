package dag

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
)

func TestEngineOrderIsDeterministic(t *testing.T) {
	mk := func(id string, deps ...string) *Node {
		return &Node{ID: id, Deps: deps, Run: func(context.Context, Inputs) (Result, error) {
			return Result{Digest: id}, nil
		}}
	}
	e, err := NewEngine([]*Node{
		mk("write", "align", "parse"),
		mk("align", "parse"),
		mk("parse"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"parse", "align", "write"}
	if got := e.Order(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestEngineRejectsCycle(t *testing.T) {
	mk := func(id string, deps ...string) *Node {
		return &Node{ID: id, Deps: deps, Run: func(context.Context, Inputs) (Result, error) {
			return Result{Digest: id}, nil
		}}
	}
	_, err := NewEngine([]*Node{mk("a", "b"), mk("b", "a")})
	if err == nil {
		t.Fatal("cycle accepted")
	}
	if !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("error = %v, want cycle", err)
	}
}

func TestEngineRejectsUnknownDependency(t *testing.T) {
	_, err := NewEngine([]*Node{{ID: "a", Deps: []string{"ghost"}, Run: func(context.Context, Inputs) (Result, error) {
		return Result{Digest: "x"}, nil
	}}})
	if err == nil || !strings.Contains(err.Error(), "dep-missing") {
		t.Fatalf("error = %v, want dep-missing", err)
	}
}

func TestRepeatRunReusesAndKeepsDigest(t *testing.T) {
	var runs int32
	nodes := []*Node{
		{ID: "parse", Spec: "root=/bundle", Run: func(_ context.Context, in Inputs) (Result, error) {
			atomic.AddInt32(&runs, 1)
			return Result{Digest: DigestOf("parse", "root=/bundle", nil, "manifest-bytes"), Value: "parsed"}, nil
		}},
		{ID: "align", Deps: []string{"parse"}, Spec: "tol=2ms", Run: func(_ context.Context, in Inputs) (Result, error) {
			atomic.AddInt32(&runs, 1)
			deps := map[string]string{"parse": in["parse"].Digest}
			return Result{Digest: DigestOf("align", "tol=2ms", deps, "aligned"), Value: "aligned"}, nil
		}},
	}
	e, err := NewEngine(nodes)
	if err != nil {
		t.Fatal(err)
	}
	first, err := e.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.Stats.Executed != 2 || first.Stats.Reused != 0 {
		t.Fatalf("first run stats = %+v", first.Stats)
	}
	if atomic.LoadInt32(&runs) != 2 {
		t.Fatalf("run count = %d, want 2", runs)
	}
	e.ResetStats()
	second, err := e.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second.Stats.Reused != 2 || second.Stats.Executed != 0 {
		t.Fatalf("second run stats = %+v", second.Stats)
	}
	if atomic.LoadInt32(&runs) != 2 {
		t.Fatalf("re-run executed nodes: count = %d", runs)
	}
	if first.Root != second.Root {
		t.Fatalf("root digest changed: %s != %s", first.Root, second.Root)
	}
	for id, st := range second.States {
		if st.Digest != first.States[id].Digest {
			t.Errorf("node %s digest changed: %s != %s", id, st.Digest, first.States[id].Digest)
		}
	}
}

func TestSpecChangeInvalidatesMemo(t *testing.T) {
	n := &Node{ID: "parse", Spec: "v1", Run: func(context.Context, Inputs) (Result, error) {
		return Result{Digest: DigestOf("parse", "v1", nil, "x")}, nil
	}}
	e, _ := NewEngine([]*Node{n})
	first, err := e.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	n.Spec = "v2"
	n.Run = func(context.Context, Inputs) (Result, error) {
		return Result{Digest: DigestOf("parse", "v2", nil, "x")}, nil
	}
	e.ResetStats()
	second, err := e.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second.Stats.Executed != 1 || second.Stats.Reused != 0 {
		t.Errorf("changed spec was not fully re-executed: %+v", second.Stats)
	}
	if first.Root == second.Root {
		t.Error("root digest did not change after a spec change")
	}
}

func TestTransientRetryRecovers(t *testing.T) {
	var calls int32
	n := &Node{ID: "read", Retries: 2, Run: func(context.Context, Inputs) (Result, error) {
		if atomic.AddInt32(&calls, 1) < 3 {
			return Result{}, Transient(errors.New("temporary packet loss"))
		}
		return Result{Digest: "ok"}, nil
	}}
	e, _ := NewEngine([]*Node{n})
	rep, err := e.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	st := rep.States["read"]
	if st.Attempts != 3 || st.Failed {
		t.Fatalf("state = %+v, want 3 attempts and success", st)
	}
	if rep.Stats.Recovered != 2 {
		t.Errorf("recovered = %d, want 2", rep.Stats.Recovered)
	}
}

func TestRetriesExhaustedReportsFirstBlocker(t *testing.T) {
	nodes := []*Node{
		{ID: "fetch", Retries: 1, Run: func(context.Context, Inputs) (Result, error) {
			return Result{}, Transient(errors.New("segment unavailable"))
		}},
		{ID: "align", Deps: []string{"fetch"}, Run: func(context.Context, Inputs) (Result, error) {
			return Result{Digest: "align"}, nil
		}},
		{ID: "write", Deps: []string{"align"}, Run: func(context.Context, Inputs) (Result, error) {
			return Result{Digest: "write"}, nil
		}},
	}
	e, _ := NewEngine(nodes)
	rep, err := e.Run(context.Background())
	if err == nil {
		t.Fatal("exhausted retries reported success")
	}
	var blocked *BlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("error type = %T, want *BlockedError", err)
	}
	if len(blocked.BlockedBy) != 1 || blocked.BlockedBy[0] != "fetch" {
		t.Fatalf("blocked_by = %v, want [fetch] (the root cause)", blocked.BlockedBy)
	}
	if !strings.Contains(err.Error(), "segment unavailable") {
		t.Errorf("error lost the cause: %v", err)
	}
	if st := rep.States["fetch"]; st.Attempts != 2 || !st.Failed {
		t.Errorf("fetch state = %+v, want 2 attempts and failed", st)
	}
	if st := rep.States["write"]; !st.Blocked || len(st.BlockedBy) != 1 || st.BlockedBy[0] != "fetch" {
		t.Errorf("write state = %+v, want blocked by fetch", st)
	}
}

func TestPermanentErrorNotRetried(t *testing.T) {
	var calls int32
	n := &Node{ID: "parse", Retries: 5, Run: func(context.Context, Inputs) (Result, error) {
		atomic.AddInt32(&calls, 1)
		return Result{}, errors.New("malformed manifest")
	}}
	e, _ := NewEngine([]*Node{n})
	if _, err := e.Run(context.Background()); err == nil {
		t.Fatal("permanent failure reported success")
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1 (no retry for permanent errors)", calls)
	}
}

func TestCancelledContextStopsRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e, _ := NewEngine([]*Node{{ID: "a", Run: func(context.Context, Inputs) (Result, error) {
		return Result{Digest: "a"}, nil
	}}})
	if _, err := e.Run(ctx); err == nil {
		t.Fatal("cancelled run reported success")
	}
}

func TestEmptyDigestRejected(t *testing.T) {
	e, _ := NewEngine([]*Node{{ID: "a", Run: func(context.Context, Inputs) (Result, error) {
		return Result{}, nil
	}}})
	if _, err := e.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "digest-empty") {
		t.Fatalf("empty digest accepted: %v", err)
	}
}

func TestDigestIndependentOfDependencyOrder(t *testing.T) {
	a := DigestOf("n", "s", map[string]string{"x": "1", "y": "2"}, "p")
	b := DigestOf("n", "s", map[string]string{"y": "2", "x": "1"}, "p")
	if a != b {
		t.Fatal("digest depends on map iteration order")
	}
	if a == DigestOf("n", "s2", map[string]string{"x": "1", "y": "2"}, "p") {
		t.Fatal("spec change did not change digest")
	}
}

func TestTransientDetection(t *testing.T) {
	wrapped := fmt.Errorf("outer: %w", Transient(errors.New("inner")))
	if !IsTransient(wrapped) {
		t.Error("transient marker lost through fmt.Errorf %w")
	}
	if IsTransient(errors.New("plain")) {
		t.Error("plain error reported as transient")
	}
}
