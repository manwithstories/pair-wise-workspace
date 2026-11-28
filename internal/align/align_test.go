package align

import (
	"testing"

	"relaycheck/internal/clock"
)

var (
	target = clock.R(2, 1)
	names  = []string{"v0", "v1", "v2"}
)

func pushAll(wm *Watermarks, t clock.Rational) {
	for _, n := range names {
		wm.Update(n, t)
	}
}

func kfAll(d *Decider, t clock.Rational) {
	for _, n := range names {
		d.ObserveKeyframe(n, t)
	}
}

func TestCutCommitsOnlyWhenAllWatermarksArrive(t *testing.T) {
	wm := NewWatermarks(names...)
	d := NewDecider(target, wm, names...)
	kfAll(d, clock.R(2, 1))

	// Two renditions at 2s, one behind: no commit.
	wm.Update("v0", clock.R(2, 1))
	wm.Update("v1", clock.R(2, 1))
	wm.Update("v2", clock.R(1500, 1000))
	if got := d.TryCommit(); len(got) != 0 {
		t.Fatalf("committed early: %+v", got)
	}
	// The laggard arrives: commit exactly one cut at t=2.
	wm.Update("v2", clock.R(2, 1))
	got := d.TryCommit()
	if len(got) != 1 || got[0].Time != clock.R(2, 1) || got[0].Gap {
		t.Fatalf("cuts = %+v", got)
	}
}

func TestMissingKeyframeWaitsThenLateKeyframeRecovers(t *testing.T) {
	wm := NewWatermarks(names...)
	d := NewDecider(target, wm, names...)
	kfAll(d, clock.R(2, 1))

	// v1's keyframe at t=4 is missing; others have it.
	d.ObserveKeyframe("v0", clock.R(4, 1))
	d.ObserveKeyframe("v2", clock.R(4, 1))
	pushAll(wm, clock.R(2, 1))
	if got := d.TryCommit(); len(got) != 1 {
		t.Fatalf("first cut = %+v", got)
	}
	// Watermark passes t=4 but keyframe missing: still waiting.
	pushAll(wm, clock.R(5, 1))
	if got := d.TryCommit(); len(got) != 0 {
		t.Fatalf("committed without keyframe: %+v", got)
	}
	// Late keyframe arrives before the 2x-target deadline (t=6): recover.
	d.ObserveKeyframe("v1", clock.R(4, 1))
	got := d.TryCommit()
	if len(got) != 1 || got[0].Time != clock.R(4, 1) || got[0].Gap {
		t.Fatalf("recovered cut = %+v", got)
	}
	if d.Gaps() != 0 {
		t.Fatalf("gaps = %d", d.Gaps())
	}
}

func TestMissingKeyframeGapAfterDoubleTarget(t *testing.T) {
	wm := NewWatermarks(names...)
	d := NewDecider(target, wm, names...)
	kfAll(d, clock.R(2, 1))
	d.ObserveKeyframe("v0", clock.R(4, 1))
	d.ObserveKeyframe("v2", clock.R(4, 1))

	pushAll(wm, clock.R(2, 1))
	d.TryCommit()
	// Watermark reaches the deadline t=6 (2x target from segment start t=2)
	// with v1's keyframe still missing: GAP cut with discontinuity.
	pushAll(wm, clock.R(6, 1))
	got := d.TryCommit()
	if len(got) != 1 || !got[0].Gap || got[0].Time != clock.R(4, 1) {
		t.Fatalf("gap cut = %+v", got)
	}
	if d.Gaps() != 1 {
		t.Fatalf("gaps = %d, want 1", d.Gaps())
	}
	// The next candidate proceeds after the GAP.
	kfAll(d, clock.R(6, 1))
	got = d.TryCommit()
	if len(got) != 1 || got[0].Time != clock.R(6, 1) || got[0].Gap {
		t.Fatalf("post-gap cut = %+v", got)
	}
}

func TestKeyframeAtExactProgramTime(t *testing.T) {
	wm := NewWatermarks(names...)
	d := NewDecider(target, wm, names...)
	// VFR: keyframe at a non-integer-frame program time is matched exactly.
	kfAll(d, clock.R(59059, 30000))
	if !d.KeyframeAt("v1", clock.R(59059, 30000)) {
		t.Fatal("keyframe at rational time not found")
	}
	if d.KeyframeAt("v1", clock.R(59060, 30000)) {
		t.Fatal("keyframe matched at wrong time")
	}
}

func TestWatermarkMinRequiresAllRenditions(t *testing.T) {
	wm := NewWatermarks(names...)
	wm.Update("v0", clock.R(10, 1))
	if _, ok := wm.Min(); ok {
		t.Fatal("min reported before all renditions seen")
	}
	wm.Update("v1", clock.R(8, 1))
	wm.Update("v2", clock.R(9, 1))
	if m, ok := wm.Min(); !ok || m != clock.R(8, 1) {
		t.Fatalf("min = %v ok=%v", m, ok)
	}
	// Watermarks are monotonic.
	wm.Update("v1", clock.R(7, 1))
	if m, _ := wm.Min(); m != clock.R(8, 1) {
		t.Fatalf("min regressed to %v", m)
	}
}
