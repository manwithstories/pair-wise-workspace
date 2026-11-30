package track

import "testing"

func TestFrameIndexNearest(t *testing.T) {
	f := NewFrameIndex([]int64{3000, 0, 6000, 9000, 3000})
	if f.Len() != 4 {
		t.Fatalf("len = %d (dedupe failed)", f.Len())
	}
	at, dist, ok := f.Nearest(4400)
	if !ok || at != 3000 || dist != 1400 {
		t.Fatalf("nearest(4400) = %d %d %v", at, dist, ok)
	}
	at, _, _ = f.Nearest(5200)
	if at != 6000 {
		t.Fatalf("nearest(5200) = %d", at)
	}
	if _, _, ok := NewFrameIndex(nil).Nearest(1); ok {
		t.Fatal("empty index reported a hit")
	}
}

func TestFrameIndexAlign(t *testing.T) {
	f := NewFrameIndex([]int64{0, 3000, 6000, 9000})
	if at, dist, snapped := f.AlignToFrames(2900, 500); !snapped || at != 3000 || dist != 100 {
		t.Fatalf("align in tolerance = %d %d %v", at, dist, snapped)
	}
	if at, _, snapped := f.AlignToFrames(4400, 500); snapped || at != 4400 {
		t.Fatalf("align outside tolerance snapped to %d", at)
	}
}

func TestFrameIndexTypicalGapVFR(t *testing.T) {
	// Variable frame rate: mixed 30fps and 60fps gaps.
	ticks := []int64{0, 3000, 4500, 6000, 7500, 9000, 12000}
	f := NewFrameIndex(ticks)
	if got := f.TypicalGap(); got != 1500 {
		t.Fatalf("typical gap = %d", got)
	}
}
