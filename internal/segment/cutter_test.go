package segment

import (
	"testing"
	"time"

	"archivectl/internal/media"
)

func vid(idx int, us int64, key bool) media.VideoElement {
	return media.VideoElement{Index: idx, PTS: us, Keyframe: key}
}

func TestKeyframeBoundaries(t *testing.T) {
	c := New(Config{Min: 2 * time.Second, Max: 10 * time.Second}, nil, 1)
	var closed []media.Segment
	for i := 0; i < 30; i++ {
		closed = append(closed, c.Push(vid(i, int64(i)*1_000_000, true))...)
	}
	finish, err := c.Finish()
	if err != nil {
		t.Fatal(err)
	}
	closed = append(closed, finish...)
	// Two full 10s segments, then the final keyframe closes a 9s tail.
	if len(closed) != 3 {
		for _, sg := range closed {
			t.Logf("from=%d to=%d vf=%d vt=%d trunc=%v", sg.FromUS, sg.ToUS, sg.FromVideoIdx, sg.ToVideoIdx, sg.Truncated)
		}
		t.Fatalf("segments = %d", len(closed))
	}
	for i := 0; i < 2; i++ {
		if closed[i].ToUS-closed[i].FromUS != 10_000_000 {
			t.Fatalf("segment %d duration %d", i, closed[i].ToUS-closed[i].FromUS)
		}
		if closed[i].Truncated {
			t.Fatalf("segment %d wrongly truncated", i)
		}
	}
	if closed[2].Truncated || closed[2].ToUS-closed[2].FromUS != 9_000_000 {
		t.Fatalf("tail = %+v", closed[2])
	}
}

func TestStreamsClosedSegmentsImmediately(t *testing.T) {
	c := New(Config{Min: 2 * time.Second, Max: 10 * time.Second}, nil, 1)
	var got int
	for i := 0; i < 12; i++ {
		got += len(c.Push(vid(i, int64(i)*1_000_000, true)))
	}
	// Keyframes each second up to the 10s maximum: nothing closes until the
	// keyframe at 11s arrives.
	if got != 1 {
		t.Fatalf("streamed segments = %d", got)
	}
}

func TestSkipsBeforeFirstKeyframe(t *testing.T) {
	c := New(DefaultConfig(), nil, 1)
	c.Push(vid(0, 0, false))
	c.Push(vid(1, 1000, false))
	var closed []media.Segment
	closed = append(closed, c.Push(vid(2, 2_000_000, true))...)
	closed = append(closed, c.Push(vid(3, 4_000_000, true))...)
	finish, err := c.Finish()
	if err != nil {
		t.Fatal(err)
	}
	segs := append(closed, finish...)
	if segs[0].FromVideoIdx != 2 || segs[0].FromUS != 2_000_000 {
		t.Fatalf("first segment starts wrong: %+v", segs[0])
	}
}

func TestNoKeyframeAtAll(t *testing.T) {
	c := New(DefaultConfig(), nil, 1)
	c.Push(vid(0, 0, false))
	if _, err := c.Finish(); err != ErrNoKeyframe {
		t.Fatalf("err = %v", err)
	}
}

func TestOverrunWithoutKeyframe(t *testing.T) {
	c := New(Config{Min: 2 * time.Second, Max: 4 * time.Second}, nil, 1)
	var closed []media.Segment
	closed = append(closed, c.Push(vid(0, 0, true))...)
	for i := 1; i <= 400; i++ { // 8 seconds without a keyframe
		closed = append(closed, c.Push(vid(i, int64(i)*20_000, false))...)
	}
	finish, err := c.Finish()
	if err != nil {
		t.Fatal(err)
	}
	closed = append(closed, finish...)
	if len(closed) != 1 || !closed[0].Truncated || closed[0].TruncReason != TruncMaxDuration {
		t.Fatalf("got %+v", closed)
	}
}

func TestConfigValidation(t *testing.T) {
	cases := []Config{
		{Min: 3 * time.Second, Max: time.Second},
		{Min: time.Second, Max: 2 * time.Second},
		{Min: 2 * time.Second, Max: 20 * time.Second},
	}
	for _, c := range cases {
		if err := c.Validate(); err == nil {
			t.Fatalf("expected error for %+v", c)
		}
	}
	if err := (Config{Min: 2 * time.Second, Max: 10 * time.Second}).Validate(); err != nil {
		t.Fatal(err)
	}
}
