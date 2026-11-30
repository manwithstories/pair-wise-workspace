package timeline

import (
	"bytes"
	"testing"
)

func sampleTimeline() *Timeline {
	return &Timeline{
		TimeBase: TimeBase{Rate: 90000},
		Tracks: []Track{
			{
				ID: "v1", Kind: KindVideo, Priority: 10,
				Clips: []Clip{
					{ID: "c1", Start: 90000, End: 270000, Source: "src-a",
						Keyframes: []int64{0, 30000}, Color: ColorMeta{Range: "limited"}},
					{ID: "c2", Start: 300000, End: 540000, Source: "src-b"},
				},
				Transitions: []Transition{
					{ID: "x1", FromClip: "c1", ToClip: "c2", Start: 270000, End: 300000},
				},
			},
			{
				ID: "a1", Kind: KindAudio, Priority: 5, SampleRate: 48000, Layout: "stereo",
				Clips: []Clip{{ID: "c3", Start: 90000, End: 540000, Source: "src-a"}},
			},
		},
	}
}

func TestParseValidateAndRoundtrip(t *testing.T) {
	data, err := Marshal(sampleTimeline())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	tl, err := Parse(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if tl.Tracks[0].ID != "v1" || tl.Tracks[1].ID != "a1" {
		t.Fatalf("轨道顺序未保留: %+v", tl.Tracks)
	}
	c1 := tl.Tracks[0].Clips[0]
	if c1.Start != 90000 || c1.End != 270000 {
		t.Fatalf("剪辑边界或非零起始丢失: %+v", c1)
	}
	if _, err := Roundtrip(tl); err != nil {
		t.Fatalf("roundtrip: %v", err)
	}
}

func TestValidateRejectsBadInput(t *testing.T) {
	cases := []struct {
		name string
		tl   *Timeline
	}{
		{"bad rate", &Timeline{TimeBase: TimeBase{Rate: 0}, Tracks: []Track{{ID: "v", Kind: KindVideo}}}},
		{"no tracks", &Timeline{TimeBase: TimeBase{Rate: 90000}}},
		{"dup track", &Timeline{TimeBase: TimeBase{Rate: 90000}, Tracks: []Track{
			{ID: "v", Kind: KindVideo}, {ID: "v", Kind: KindVideo}}}},
		{"bad clip", &Timeline{TimeBase: TimeBase{Rate: 90000}, Tracks: []Track{
			{ID: "v", Kind: KindVideo, Clips: []Clip{{ID: "c", Start: 10, End: 5}}}}}},
		{"bad sample rate", &Timeline{TimeBase: TimeBase{Rate: 90000}, Tracks: []Track{
			{ID: "a", Kind: KindAudio, SampleRate: 4000, Layout: "mono"}}}},
		{"dangling transition", &Timeline{TimeBase: TimeBase{Rate: 90000}, Tracks: []Track{
			{ID: "v", Kind: KindVideo, Transitions: []Transition{
				{ID: "x", FromClip: "nope", ToClip: "nope2", Start: 0, End: 1}}}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := Validate(tc.tl); err == nil || IsInternal(err) {
				t.Fatalf("期望输入类错误，得到 %v", err)
			}
		})
	}
}

func TestRepairPacketsDedupReorderWrap(t *testing.T) {
	// 乱序 + 重复 + 一次 2^33 回绕（回绕前 PTS 接近周期边界）。
	pkts := []Packet{
		{Seq: 2, PTS: 200, Source: "s"},
		{Seq: 1, PTS: 100, Source: "s"},
		{Seq: 3, PTS: 200, Dup: true, Source: "s"},
		{Seq: 4, PTS: WrapMod - 100, Source: "s"},
		{Seq: 5, PTS: 50, Source: "s"}, // 回绕
	}
	out, stats, err := RepairPackets("v1", pkts, 5)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if stats.Duplicates != 1 || stats.Reordered != 1 || stats.Wrapped != 1 {
		t.Fatalf("统计异常: %+v", stats)
	}
	if !out[0].Reordered {
		t.Fatal("排序后被前移的 seq=1 应标记为乱序")
	}
	if len(out) != 4 {
		t.Fatalf("去重后期望 4 包，得到 %d", len(out))
	}
	for i := 1; i < len(out); i++ {
		if out[i].FixedPTS < out[i-1].FixedPTS {
			t.Fatalf("修复后 PTS 非单调: %d < %d", out[i].FixedPTS, out[i-1].FixedPTS)
		}
	}
	if last := out[len(out)-1].FixedPTS; last != WrapMod+50 {
		t.Fatalf("回绕修复错误，期望 %d 得到 %d", WrapMod+50, last)
	}
}

func TestRepairRejectsBackwardBeyondTolerance(t *testing.T) {
	pkts := []Packet{{Seq: 1, PTS: 1000}, {Seq: 2, PTS: 900}}
	_, _, err := RepairPackets("v1", pkts, 10)
	if err == nil || IsInternal(err) {
		t.Fatalf("期望可定位输入错误，得到 %v", err)
	}
	// 容差内倒退被钳制，不报错。
	out, _, err := RepairPackets("v1", pkts, 200)
	if err != nil {
		t.Fatalf("容差内倒退不应报错: %v", err)
	}
	if out[1].FixedPTS != 1000 {
		t.Fatalf("抖动未钳制: %d", out[1].FixedPTS)
	}
}

func TestAdd64Overflow(t *testing.T) {
	max := int64(^uint64(0) >> 1)
	if _, ok := Add64(max, 1); ok {
		t.Fatal("期望检测到溢出")
	}
	if v, ok := Add64(max, -1); !ok || v != max-1 {
		t.Fatalf("普通加法错误: %d %v", v, ok)
	}
}
