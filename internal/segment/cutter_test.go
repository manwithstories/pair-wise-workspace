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
	// A keyframe every second; the 2s minimum groups two of them per segment.
	for i := 0; i < 30; i++ {
		us := int64(i) * 1_000_000
		c.Push(vid(i, us, true))
	}
	segs, err := c.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 15 {
		t.Fatalf("segments = %d", len(segs))
	}
	for i := 0; i < 14; i++ {
		if segs[i].ToUS-segs[i].FromUS != 2_000_000 {
			t.Fatalf("segment %d duration %d", i, segs[i].ToUS-segs[i].FromUS)
		}
		if segs[i].Truncated {
			t.Fatalf("segment %d wrongly truncated", i)
		}
	}
	last := segs[len(segs)-1]
	if !last.Truncated {
		t.Fatal("trailing segment must be marked truncated")
	}
}

func TestSkipsBeforeFirstKeyframe(t *testing.T) {
	c := New(DefaultConfig(), nil, 1)
	c.Push(vid(0, 0, false))
	c.Push(vid(1, 1000, false))
	c.Push(vid(2, 2_000_000, true))
	c.Push(vid(3, 4_000_000, true))
	segs, err := c.Finish()
	if err != nil {
		t.Fatal(err)
	}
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
	c.Push(vid(0, 0, true))
	for i := 1; i <= 300; i++ { // 6 seconds without a keyframe
		c.Push(vid(i, int64(i)*20_000, false))
	}
	segs, err := c.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 1 || !segs[0].Truncated || segs[0].TruncReason != "no keyframe within maximum duration" {
		t.Fatalf("got %+v", segs)
	}
}

func TestConfigValidation(t *testing.T) {
	if err := (Config{Min: 3 * time.Second, Max: time.Second}).Validate(); err == nil {
		t.Fatal("expected error")
	}
	if err := (Config{Min: 2 * time.Second, Max: 10 * time.Second}).Validate(); err != nil {
		t.Fatal(err)
	}
}
