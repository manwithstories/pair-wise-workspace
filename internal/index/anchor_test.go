package index

import (
	"testing"

	"relay/internal/clock"
	"relay/internal/fanout"
	"relay/internal/fault"
)

func pk(seq uint64, start int64, frames int) fanout.Packet {
	return fanout.Packet{Seq: seq, Layer: fanout.KindHigh, BitDepth: 24, RelayStart: start,
		Frames: frames, Channels: 2, Group: seq / fanout.GroupSize, Index: int(seq % fanout.GroupSize), Payload: []byte{byte(seq)}}
}

func TestAnchorsRecordKeyframeStarts(t *testing.T) {
	ix := NewIndex(fanout.KindHigh)
	// Packets of 4800 frames each start exactly on 100 ms boundaries.
	for i := int64(0); i < 5; i++ {
		if err := ix.Add(pk(uint64(i), i*clock.KeyframeEvery, int(clock.KeyframeEvery))); err != nil {
			t.Fatal(err)
		}
	}
	// A non-anchored packet must be ignored by Add.
	if err := ix.Add(pk(99, 100, 100)); err != nil {
		t.Fatal(err)
	}
	if ix.Len() != 5 {
		t.Fatalf("anchors %d, want 5", ix.Len())
	}
	if err := ix.Verify(); err != nil {
		t.Fatal(err)
	}
	if a := ix.Anchors()[2]; a.Frame != 2*clock.KeyframeEvery || a.Duration() != clock.KeyframeEvery {
		t.Fatalf("anchor %+v", a)
	}
}

func TestExtendCoversMultiPacketIntervals(t *testing.T) {
	ix := NewIndex(fanout.KindHigh)
	// Three 1600-frame packets fill the first 100 ms interval exactly.
	ix.Add(pk(0, 0, 1600))
	ix.Extend(pk(1, 1600, 1600))
	ix.Extend(pk(2, 3200, 1600))
	ix.Add(pk(3, 4800, 1600))
	ix.Extend(pk(4, 6400, 1600))
	ix.Add(pk(5, 9600, 1600))
	ix.Seal(11200)
	anchors := ix.Anchors()
	if anchors[0].EndFrame != 4800 || anchors[1].EndFrame != 9600 {
		t.Fatalf("anchors %+v", anchors)
	}
	if err := ix.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyRejectsUnalignedAndDiscontinuousAnchors(t *testing.T) {
	ix := NewIndex(fanout.KindLow)
	a := pk(0, 0, 4800)
	a.Layer = fanout.KindLow
	ix.anchors = append(ix.anchors, Anchor{Layer: fanout.KindLow, Frame: 0, EndFrame: 4800})
	ix.anchors = append(ix.anchors, Anchor{Layer: fanout.KindLow, Frame: 9600, EndFrame: 14400})
	if err := ix.Verify(); err == nil || fault.CodeOf(err) != string(fault.CodeBoundaryMismatch) {
		t.Fatalf("want boundary mismatch, got %v", err)
	}
}

func TestCrossCheckMatchesLayersByFrame(t *testing.T) {
	a, b := NewIndex(fanout.KindHigh), NewIndex(fanout.KindLow)
	for i := int64(0); i < 3; i++ {
		a.Add(pk(uint64(i), i*clock.KeyframeEvery, int(clock.KeyframeEvery)))
		p := pk(uint64(i*7), i*clock.KeyframeEvery, int(clock.KeyframeEvery))
		p.Layer = fanout.KindLow
		b.Add(p)
	}
	if err := a.CrossCheck(b); err != nil {
		t.Fatal(err)
	}
	if got := b.HitRate(a); got != 1 {
		t.Fatalf("hit rate %v", got)
	}

	// Shift one layer's anchor and require a mismatch at that frame.
	c := NewIndex(fanout.KindMid)
	c.anchors = append(c.anchors, Anchor{Layer: fanout.KindMid, Frame: 0, EndFrame: 4800})
	c.anchors = append(c.anchors, Anchor{Layer: fanout.KindMid, Frame: 4800, EndFrame: 9600})
	c.anchors = append(c.anchors, Anchor{Layer: fanout.KindMid, Frame: 14400, EndFrame: 19200})
	err := c.CrossCheck(a)
	if err == nil {
		t.Fatal("expected mismatch")
	}
	var fe *fault.Error
	if !asFault(err, &fe) || fe.Frame != 14400 {
		t.Fatalf("mismatch not located: %v", err)
	}
}

func TestFrameOfLocatesInterval(t *testing.T) {
	ix := NewIndex(fanout.KindHigh)
	ix.Add(pk(0, 0, int(clock.KeyframeEvery)))
	ix.Add(pk(1, clock.KeyframeEvery, int(clock.KeyframeEvery)))
	if a, ok := ix.FrameOf(clock.KeyframeEvery + 10); !ok || a.Frame != clock.KeyframeEvery {
		t.Fatalf("FrameOf returned %+v %v", a, ok)
	}
	if _, ok := ix.FrameOf(clock.KeyframeEvery * 2); ok {
		t.Fatal("frame past the last anchor must not resolve")
	}
}

func asFault(err error, target **fault.Error) bool {
	for err != nil {
		if fe, ok := err.(*fault.Error); ok {
			*target = fe
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
