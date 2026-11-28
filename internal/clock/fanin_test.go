package clock

import (
	"testing"

	"bcastq/internal/media"
)

var tb1000 = media.Rat{Num: 1000, Den: 1} // 1 tick = 1ms

func TestFanInAligned(t *testing.T) {
	bounds := []Boundary{
		{Name: "low", FirstPTS: 0, LastPTS: 10000, SyncTicks: []int64{0, 2000}},
		{Name: "mid", FirstPTS: 5, LastPTS: 10004, SyncTicks: []int64{4, 2003}},
		{Name: "hi", FirstPTS: 10, LastPTS: 10010, SyncTicks: []int64{9, 2009}},
	}
	v, faults := FanIn(bounds, tb1000, 20) // 允许 20ms
	if len(faults) != 0 || v.Blocked {
		t.Fatalf("aligned fan-in must pass: %v faults=%v", v, faults)
	}
	if v.HeadDriftTick != 10 || v.TailDriftTick != 10 || v.SyncDriftTick != 9 {
		t.Fatalf("drift calc wrong: %+v", v)
	}
}

func TestFanInDriftBlocksAndNamesReps(t *testing.T) {
	bounds := []Boundary{
		{Name: "low", FirstPTS: 0, LastPTS: 10000, SyncTicks: []int64{0}},
		{Name: "mid", FirstPTS: 2, LastPTS: 10002, SyncTicks: []int64{2}},
		// high 档首帧 PTS 错位 50ms，超出 20ms 限制。
		{Name: "hi", FirstPTS: 50, LastPTS: 10050, SyncTicks: []int64{50}},
	}
	v, faults := FanIn(bounds, tb1000, 20)
	if !v.Blocked || !faults.HasCode(media.FaultClockDrift) {
		t.Fatalf("drift must block: %v faults=%v", v, faults)
	}
	if len(v.Participating) != 1 || v.Participating[0] != "hi" {
		t.Fatalf("participating reps wrong: %v", v.Participating)
	}
	if v.DriftMillis < 49 {
		t.Fatalf("drift ms=%v want ~50", v.DriftMillis)
	}
}

func TestFanInTailDrift(t *testing.T) {
	bounds := []Boundary{
		{Name: "a", FirstPTS: 0, LastPTS: 10000, SyncTicks: []int64{0}},
		{Name: "b", FirstPTS: 0, LastPTS: 10040, SyncTicks: []int64{0}}, // 尾部错位 40ms
	}
	v, faults := FanIn(bounds, tb1000, 20)
	if !v.Blocked || v.TailDriftTick != 40 {
		t.Fatalf("tail drift not caught: %v %v", v, faults)
	}
}

func TestFanInEmpty(t *testing.T) {
	if _, faults := FanIn(nil, tb1000, 20); !faults.HasCode(media.FaultArgument) {
		t.Fatalf("empty input must error: %v", faults)
	}
}

func TestMedian(t *testing.T) {
	if median([]int64{50, 0, 2}) != 2 {
		t.Fatal("median wrong")
	}
	if median([]int64{7, 1}) != 7 { // len 2 取上中位
		t.Fatal("median even wrong")
	}
}
