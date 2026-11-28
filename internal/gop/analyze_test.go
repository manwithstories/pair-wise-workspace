package gop

import (
	"testing"

	"bcastq/internal/media"
)

// 公共时基 1000 ticks/秒，1 tick = 1ms，便于断言。
var tb1000 = media.Rat{Num: 1000, Den: 1}

func makeSamples(n int, syncEvery int) []Sample {
	out := make([]Sample, n)
	for i := 0; i < n; i++ {
		out[i] = Sample{
			Idx: i, IsSync: syncEvery > 0 && i%syncEvery == 0,
			HasIDR:    syncEvery > 0 && i%syncEvery == 0,
			StartTick: int64(i * 40), EndTick: int64((i + 1) * 40),
			FileStart: int64(i * 100), FileEnd: int64((i + 1) * 100),
		}
	}
	return out
}

func TestAnalyzeClean(t *testing.T) {
	s := makeSamples(12, 6) // 每 6 帧一个同步帧，间隔 240ms
	r := Analyze(s, tb1000, nil)
	if r.KeyframeCount != 2 || r.GopMaxTick != 240 || r.MissingCount != 0 {
		t.Fatalf("clean report wrong: %+v", r)
	}
	if r.DamagedTick != 0 || len(r.Segments) != 0 {
		t.Fatalf("clean material must have no damage: %+v", r)
	}
	if r.GopMaxMillis != 240 {
		t.Fatalf("gop max ms=%v", r.GopMaxMillis)
	}
}

func TestAnalyzeMissingAndNalFault(t *testing.T) {
	s := makeSamples(12, 6)
	s[3].Missing = true
	s[4].NALFault = true // 与 3 连续，应合并为一个区段
	s[8].NALFault = true // 孤立，第二个区段
	r := Analyze(s, tb1000, nil)
	if r.MissingCount != 1 {
		t.Fatalf("missing=%d", r.MissingCount)
	}
	if len(r.Segments) != 2 {
		t.Fatalf("segments=%d want 2: %+v", len(r.Segments), r.Segments)
	}
	// 第一区段覆盖样本 3、4：[120,200) 共 80ms；第二区段样本 8：40ms。
	if r.Segments[0].StartTick != 120 || r.Segments[0].EndTick != 200 {
		t.Fatalf("seg0 range wrong: %+v", r.Segments[0])
	}
	if r.DamagedTick != 120 || r.DamagedMillis != 120 {
		t.Fatalf("damaged=%dms want 120", r.DamagedTick)
	}
}

func TestIDRConflictPropagatesToGOP(t *testing.T) {
	s := makeSamples(12, 6)
	// 同步帧样本 6 发生 IDR 冲突，整个 GOP（6..11）应被标记。
	conflicts := map[int]bool{6: true}
	r := Analyze(s, tb1000, conflicts)
	if len(r.Segments) != 1 {
		t.Fatalf("segments=%d want 1", len(r.Segments))
	}
	seg := r.Segments[0]
	if seg.StartTick != 240 || seg.EndTick != 480 || len(seg.Samples) != 6 {
		t.Fatalf("GOP propagation wrong: %+v", seg)
	}
}

func TestEmptyInput(t *testing.T) {
	r := Analyze(nil, tb1000, nil)
	if r.KeyframeCount != 0 || r.DamagedTick != 0 || len(r.Segments) != 0 {
		t.Fatalf("empty report must be zero value: %+v", r)
	}
}
