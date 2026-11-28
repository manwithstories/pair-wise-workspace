package barrier

import "testing"

const ms = 1_000_000

func TestWatermarkWaitsForAllTracks(t *testing.T) {
	b := New()
	b.Register("audio", 100*ms)
	b.Register("video", 150*ms)
	b.Advance("audio", 1000*ms)
	if got := b.Watermark(); got != 0 {
		t.Fatalf("watermark moved before video reported: %d", got)
	}
	b.Advance("video", 500*ms)
	// min(audio 1000-100, video 500-150) = 350ms
	if got := b.Watermark(); got != 350*ms {
		t.Fatalf("watermark=%d want %d", got, 350*ms)
	}
}

func TestWatermarkMonotonic(t *testing.T) {
	b := New()
	b.Register("a", 50*ms)
	b.Advance("a", 1000*ms)
	w1 := b.Watermark()
	b.Advance("a", 900*ms) // frontier regression ignored
	if got := b.Watermark(); got != w1 {
		t.Fatalf("watermark regressed: %d -> %d", w1, got)
	}
}

func TestLateEventQuarantined(t *testing.T) {
	b := New()
	b.Register("a", 100*ms)
	b.Advance("a", 1000*ms) // watermark = 900ms
	b.SubmitEvent(500*ms, "too-late")
	b.SubmitEvent(950*ms, "pending")
	if len(b.Quarantine) != 1 || b.Quarantine[0].Value != "too-late" {
		t.Fatalf("quarantine=%+v", b.Quarantine)
	}
	if b.Pending() != 1 {
		t.Fatalf("pending=%d", b.Pending())
	}
}

func TestCommitOrderAndDrain(t *testing.T) {
	b := New()
	b.Register("a", 100*ms)
	b.SubmitEvent(300*ms, "c")
	b.SubmitEvent(100*ms, "a")
	b.SubmitEvent(200*ms, "b")
	b.Advance("a", 400*ms) // watermark = 300ms, commits a,b,c
	out := b.DrainCommitted()
	if len(out) != 3 {
		t.Fatalf("committed %d events", len(out))
	}
	got := []string{out[0].Value.(string), out[1].Value.(string), out[2].Value.(string)}
	if got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("order %v", got)
	}
	if out := b.DrainCommitted(); len(out) != 0 {
		t.Fatalf("drain not empty: %v", out)
	}
}

func TestDeactivateUnblocksWatermark(t *testing.T) {
	b := New()
	b.Register("a", 100*ms)
	b.Register("v", 100*ms)
	b.Advance("a", 500*ms)
	if b.Watermark() != 0 {
		t.Fatal("watermark moved with video silent")
	}
	b.Deactivate("v")
	if got := b.Watermark(); got != 400*ms {
		t.Fatalf("watermark=%d want %d", got, 400*ms)
	}
}

func TestFlushCommitsRemainder(t *testing.T) {
	b := New()
	b.Register("a", 100*ms)
	b.SubmitEvent(10*ms, "x")
	b.SubmitEvent(20*ms, "y")
	out := b.Flush()
	if len(out) != 2 || b.Pending() != 0 {
		t.Fatalf("flush out=%v pending=%d", out, b.Pending())
	}
}
