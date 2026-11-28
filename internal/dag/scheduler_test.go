package dag

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"bcast/internal/fault"
)

func openTestJournal(t *testing.T) (*Journal, string) {
	t.Helper()
	dir := t.TempDir()
	j, err := OpenJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	return j, dir
}

func okNode(id string, deps ...string) Node {
	return Node{ID: id, Deps: deps, Run: func(context.Context) (string, error) { return "h-" + id, nil }}
}

func TestCycleRejected(t *testing.T) {
	j, _ := openTestJournal(t)
	_, err := NewScheduler(j, 2, 1,
		Node{ID: "a", Deps: []string{"b"}, Run: okNode("a").Run},
		Node{ID: "b", Deps: []string{"a"}, Run: okNode("b").Run},
	)
	if err == nil {
		t.Fatal("cycle must be rejected")
	}
}

func TestRunAllAndIdempotentRerun(t *testing.T) {
	j, _ := openTestJournal(t)
	nodes := []Node{
		okNode("ingest"),
		okNode("decode", "ingest"),
		okNode("mux", "decode"),
	}
	s, err := NewScheduler(j, 2, 2, nodes...)
	if err != nil {
		t.Fatal(err)
	}
	rep := s.Run(context.Background())
	if rep.Err != nil || len(rep.Completed) != 3 {
		t.Fatalf("rep %+v err %v", rep, rep.Err)
	}
	// Rerun: everything skipped, zero duplicates, zero attempts.
	rep2 := s.Run(context.Background())
	if len(rep2.Skipped) != 3 || len(rep2.Completed) != 0 {
		t.Fatalf("rerun rep %+v", rep2)
	}
	if rep2.Duplicates != 0 {
		t.Fatalf("duplicates %d", rep2.Duplicates)
	}
	for id, a := range rep2.Attempts {
		t.Fatalf("rerun attempted %s %d times", id, a)
	}
}

func TestRetryOnTransientIO(t *testing.T) {
	j, _ := openTestJournal(t)
	var calls atomic.Int32
	n := Node{ID: "mux", Run: func(context.Context) (string, error) {
		if calls.Add(1) < 3 {
			return "", fault.New(fault.KindIO, "mux", -1, -1, "transient")
		}
		return "h", nil
	}}
	s, _ := NewScheduler(j, 1, 5, n)
	rep := s.Run(context.Background())
	if rep.Err != nil || rep.Attempts["mux"] != 3 {
		t.Fatalf("rep %+v err %v", rep, rep.Err)
	}
}

func TestDeterministicFaultNotRetried(t *testing.T) {
	j, _ := openTestJournal(t)
	var calls atomic.Int32
	bad := Node{ID: "probe", Run: func(context.Context) (string, error) {
		calls.Add(1)
		return "", fault.New(fault.KindUnknownCodec, "probe", 1, -1, "vp9")
	}}
	s, _ := NewScheduler(j, 1, 5,
		okNode("ingest"),
		bad,
		okNode("mux", "probe"),
		okNode("verify", "mux"),
	)
	// probe has no deps; make ingest a dep to get a chain.
	s, _ = NewScheduler(j, 1, 5,
		okNode("ingest"),
		Node{ID: "probe", Deps: []string{"ingest"}, Run: bad.Run},
		okNode("mux", "probe"),
		okNode("verify", "mux"),
	)
	rep := s.Run(context.Background())
	if calls.Load() != 1 {
		t.Fatalf("deterministic fault retried %d times", calls.Load())
	}
	if rep.FirstBlocked != "probe" {
		t.Fatalf("first blocked %q", rep.FirstBlocked)
	}
	if len(rep.Blocked) != 3 { // probe, mux, verify
		t.Fatalf("blocked %v", rep.Blocked)
	}
	// The failure must leave a checkpoint for the next shift.
	if _, ok := j.Checkpoint("probe"); !ok {
		t.Fatal("checkpoint missing")
	}
}

func TestIndependentBranchesContinue(t *testing.T) {
	j, _ := openTestJournal(t)
	fail := Node{ID: "a1", Run: func(context.Context) (string, error) {
		return "", fault.New(fault.KindCorrupt, "a1", -1, -1, "bad")
	}}
	slow := okNode("b1")
	slow.Run = func(context.Context) (string, error) {
		time.Sleep(50 * time.Millisecond)
		return "h", nil
	}
	s, _ := NewScheduler(j, 4, 1, fail, slow, okNode("a2", "a1"), okNode("b2", "b1"))
	rep := s.Run(context.Background())
	if rep.FirstBlocked != "a1" {
		t.Fatalf("first blocked %q", rep.FirstBlocked)
	}
	// The independent b branch must have completed.
	found := false
	for _, c := range rep.Completed {
		if c == "b2" {
			found = true
		}
	}
	if !found {
		t.Fatalf("independent branch did not complete: %+v", rep)
	}
}

func TestJournalSurvivesReopen(t *testing.T) {
	j, dir := openTestJournal(t)
	if dup, err := j.Mark("k1", "hash1", 1); err != nil || dup {
		t.Fatal("first mark")
	}
	if dup, _ := j.Mark("k1", "hash1", 1); !dup {
		t.Fatal("second mark must report duplicate")
	}
	j2, err := OpenJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := j2.Done("k1"); !ok || e.OutputHash != "hash1" {
		t.Fatal("journal did not persist")
	}
}

// A skip chain ending at a not-done node must launch that node exactly
// once (regression: ready() used to leave the node in pending state, so
// the initial ready scan launched it a second time).
func TestSkipChainLaunchesNextNodeOnce(t *testing.T) {
	j, _ := openTestJournal(t)
	if _, err := j.Mark("a", "h", 1); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	b := Node{ID: "b", Deps: []string{"a"}, Run: func(context.Context) (string, error) {
		calls.Add(1)
		return "h-b", nil
	}}
	c := Node{ID: "c", Deps: []string{"b"}, Run: func(context.Context) (string, error) {
		calls.Add(1)
		return "h-c", nil
	}}
	s, err := NewScheduler(j, 2, 1, okNode("a"), b, c)
	if err != nil {
		t.Fatal(err)
	}
	rep := s.Run(context.Background())
	if rep.Err != nil {
		t.Fatal(rep.Err)
	}
	if calls.Load() != 2 {
		t.Fatalf("nodes ran %d times, want 2", calls.Load())
	}
	if rep.Duplicates != 0 {
		t.Fatalf("duplicates %d", rep.Duplicates)
	}
}
