package jitter

import "testing"

func pushSeq(q *Queue, seq uint16, sendMs, arrMs int64) {
	q.Push(seq, sendMs*1_000_000, arrMs*1_000_000, int(seq))
}

func drainSeqs(q *Queue, nowMs int64) (vals []int, lost int) {
	for _, e := range q.Drain(nowMs * 1_000_000) {
		if e.Lost {
			lost++
		} else {
			vals = append(vals, e.Value.(int))
		}
	}
	return vals, lost
}

func TestInOrderDrain(t *testing.T) {
	q := New()
	for i := 0; i < 5; i++ {
		pushSeq(q, uint16(i), int64(i*20), int64(i*20)+5)
	}
	vals, lost := drainSeqs(q, 500)
	if lost != 0 || len(vals) != 5 {
		t.Fatalf("got vals=%v lost=%d", vals, lost)
	}
	for i, v := range vals {
		if v != i {
			t.Fatalf("out of order at %d: %v", i, vals)
		}
	}
}

func TestReorderAndDuplicate(t *testing.T) {
	q := New()
	pushSeq(q, 0, 0, 5)
	pushSeq(q, 2, 40, 50)
	pushSeq(q, 1, 20, 60) // reordered arrival
	pushSeq(q, 1, 20, 61) // duplicate of buffered seq
	pushSeq(q, 0, 0, 62)  // duplicate of already emitted position
	vals, lost := drainSeqs(q, 1000)
	if lost != 0 {
		t.Fatalf("unexpected loss: %d", lost)
	}
	if len(vals) != 3 || vals[0] != 0 || vals[1] != 1 || vals[2] != 2 {
		t.Fatalf("bad order: %v", vals)
	}
	if q.DupCount != 2 {
		t.Fatalf("duplicates=%d want 2", q.DupCount)
	}
}

func TestSequenceWrap(t *testing.T) {
	q := New()
	pushSeq(q, 65534, 0, 5)
	pushSeq(q, 65535, 20, 25)
	pushSeq(q, 0, 40, 45) // wrap
	pushSeq(q, 1, 60, 65)
	vals, lost := drainSeqs(q, 1000)
	if lost != 0 {
		t.Fatalf("unexpected loss: %d", lost)
	}
	want := []int{65534, 65535, 0, 1}
	if len(vals) != len(want) {
		t.Fatalf("got %v", vals)
	}
	for i := range want {
		if vals[i] != want[i] {
			t.Fatalf("wrap order got %v want %v", vals, want)
		}
	}
}

func TestGapMarkedLost(t *testing.T) {
	q := New()
	pushSeq(q, 0, 0, 5)
	pushSeq(q, 2, 40, 45) // seq 1 never arrives
	vals, lost := drainSeqs(q, 1000)
	if lost != 1 {
		t.Fatalf("lost=%d want 1", lost)
	}
	if len(vals) != 2 || vals[0] != 0 || vals[1] != 2 {
		t.Fatalf("bad vals %v", vals)
	}
	if q.Lost != 1 {
		t.Fatalf("q.Lost=%d", q.Lost)
	}
}

func TestDeadlineNotEarly(t *testing.T) {
	q := New()
	pushSeq(q, 0, 0, 100) // arrives at 100ms; target >= 20ms
	vals, _ := drainSeqs(q, 110)
	if len(vals) != 0 {
		t.Fatalf("released before deadline")
	}
	vals, _ = drainSeqs(q, 1000)
	if len(vals) != 1 {
		t.Fatalf("never released")
	}
}

func TestTargetClamped(t *testing.T) {
	q := New()
	// Huge jitter spikes must not push the target past 120ms.
	for i := 0; i < 100; i++ {
		pushSeq(q, uint16(i), int64(i*20), int64(i*20)+int64((i%7)*200))
	}
	if got := q.Target(); got > MaxTargetNs {
		t.Fatalf("target %d exceeds max", got)
	}
	// Zero jitter must not pull the target below 20ms.
	q2 := New()
	for i := 0; i < 100; i++ {
		pushSeq(q2, uint16(i), int64(i*20), int64(i*20))
	}
	if got := q2.Target(); got < MinTargetNs {
		t.Fatalf("target %d below min", got)
	}
}

func TestStartupReorderRebasesHead(t *testing.T) {
	q := New()
	// The stream base is 0, but 2 and 1 arrive first (capture startup
	// reorder). Nothing has emitted yet, so the head must rebase.
	pushSeq(q, 2, 40, 20)
	pushSeq(q, 1, 20, 25)
	pushSeq(q, 0, 0, 30)
	vals, lost := drainSeqs(q, 1000)
	if lost != 0 || len(vals) != 3 || vals[0] != 0 || vals[1] != 1 || vals[2] != 2 {
		t.Fatalf("vals=%v lost=%d", vals, lost)
	}
	if q.DupCount != 0 {
		t.Fatalf("startup reorder miscounted as duplicate: %d", q.DupCount)
	}
}

func TestLateAfterEmitIsDuplicate(t *testing.T) {
	q := New()
	pushSeq(q, 1, 20, 20)
	pushSeq(q, 2, 40, 25)
	if vals, _ := drainSeqs(q, 1000); len(vals) != 2 {
		t.Fatalf("drain=%v", vals)
	}
	pushSeq(q, 0, 0, 30) // arrives after emission: too late
	if q.DupCount != 1 {
		t.Fatalf("late packet not counted as duplicate: %d", q.DupCount)
	}
}

func TestFlushEmitsRemainder(t *testing.T) {
	q := New()
	pushSeq(q, 0, 0, 5)
	pushSeq(q, 2, 40, 45)
	out := q.Flush()
	if len(out) != 3 || !out[1].Lost || out[2].Value.(int) != 2 {
		t.Fatalf("flush got %+v", out)
	}
	if q.Pending() != 0 {
		t.Fatalf("pending=%d", q.Pending())
	}
}
