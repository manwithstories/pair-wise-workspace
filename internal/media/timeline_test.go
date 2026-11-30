package media

import "testing"

func TestNonZeroStartPreserved(t *testing.T) {
	c := NewClock(90000, 32, 5*NsPerSecond) // archive starts at t=5s
	ts := c.ToNs(9000)                      // first observed tick anchors
	if !ts.Valid || ts.Ns != 5*NsPerSecond {
		t.Fatalf("anchor: got %v", ts)
	}
	ts = c.ToNs(9000 + 90000) // +1s of 90 kHz ticks
	if !ts.Valid || ts.Ns != 6*NsPerSecond {
		t.Fatalf("non-zero start: got %v, want 6s", ts)
	}
}

func TestWrap90kHz(t *testing.T) {
	c := NewClock(90000, 32, 0)
	const max32 = uint64(1) << 32
	start := uint32(max32 - 45000) // 0.5s before wrap
	if ts := c.ToNs(start); !ts.Valid || ts.Ns != 0 {
		t.Fatalf("anchor: got %v", ts)
	}
	// 1s later the counter has wrapped past 2^32
	ts := c.ToNs(uint32(45000))
	if !ts.Valid {
		t.Fatalf("wrapped ts invalid: %v", ts)
	}
	if ts.Ns != NsPerSecond {
		t.Fatalf("wrap: got %v, want 1s", ts)
	}
	if c.Wraps() != 1 {
		t.Fatalf("wraps=%d, want 1", c.Wraps())
	}
}

func TestWrap48kHz(t *testing.T) {
	c := NewClock(48000, 32, 2*NsPerSecond)
	const max32 = uint64(1) << 32
	start := uint32(max32 - 24000) // 0.5s before wrap
	c.ToNs(start)
	ts := c.ToNs(uint32(24000)) // 0.5s after wrap
	if !ts.Valid || ts.Ns != 3*NsPerSecond {
		t.Fatalf("48kHz wrap: got %v, want 3s", ts)
	}
}

func TestBackwardWrapLatePacket(t *testing.T) {
	c := NewClock(90000, 32, 0)
	const max32 = uint64(1) << 32
	c.ToNs(uint32(max32 - 1000))
	c.ToNs(2000) // forward wrap
	// A straggler from before the wrap arrives late.
	ts := c.ToNs(uint32(max32 - 500))
	if !ts.Valid {
		t.Fatalf("late packet invalid: %v", ts)
	}
	if ts.Ns >= NsPerSecond || ts.Ns < 0 {
		t.Fatalf("late packet mapped to %v, want small positive ns", ts)
	}
}

func TestInvalidTimestampKeepsReason(t *testing.T) {
	c := &Clock{} // zero rate
	ts := c.ToNs(42)
	if ts.Valid {
		t.Fatal("expected invalid timestamp")
	}
	if ts.Err == "" {
		t.Fatal("error reason lost")
	}
	if ts.Ns != 0 {
		t.Fatalf("invalid timestamp must not fabricate a value, got %d", ts.Ns)
	}
}

func TestSyncErrorPropagatesReason(t *testing.T) {
	bad := Bad("clock wrap ambiguous")
	if got := SyncError(bad, OK(10)); got.Valid || got.Err == "" {
		t.Fatalf("sync error must propagate reason, got %v", got)
	}
	if got := SyncError(OK(100), OK(160)); !got.Valid || got.Ns != 60 {
		t.Fatalf("sync error: got %v, want 60", got)
	}
}
