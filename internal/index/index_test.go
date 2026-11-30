package index

import (
	"medialine/internal/timeline"
	"testing"
)

func sampleTimeline() *timeline.Timeline {
	return &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: 90000},
		Tracks: []timeline.Track{
			{
				ID: "v1", Kind: timeline.KindVideo,
				Clips: []timeline.Clip{
					{ID: "c1", Start: 100, End: 300, Keyframes: []int64{0, 50, 100}},
					{ID: "c2", Start: 400, End: 600, Keyframes: []int64{0, 100}},
				},
				Transitions: []timeline.Transition{
					{ID: "x1", FromClip: "c1", ToClip: "c2", Start: 300, End: 400},
				},
			},
		},
	}
}

func TestBuildBoundaryAndKeyframes(t *testing.T) {
	ix, err := Build(sampleTimeline())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	// 期望 PTS 序列：剪辑关键帧 + 剪辑/转场边界；同 PTS 的不同片段各自登记。
	want := []int64{100, 150, 200, 300, 300, 400, 400, 500, 600}
	if len(ix.Entries) != len(want) {
		t.Fatalf("索引项数量错误: got=%d want=%d (%+v)", len(ix.Entries), len(want), ix.Entries)
	}
	for i, e := range ix.Entries {
		if e.PTS != want[i] {
			t.Fatalf("第 %d 项 PTS=%d，期望 %d", i, e.PTS, want[i])
		}
	}
	if ix.Entries[0].Kind != KindBoundary {
		t.Fatal("剪辑起点必须是边界关键帧")
	}
}

func TestBuildDeterministic(t *testing.T) {
	a, err := Build(sampleTimeline())
	if err != nil {
		t.Fatal(err)
	}
	b, err := Build(sampleTimeline())
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Entries) != len(b.Entries) {
		t.Fatal("重复构建索引长度不一致")
	}
	for i := range a.Entries {
		if a.Entries[i] != b.Entries[i] {
			t.Fatalf("重复构建结果不确定 @%d: %+v vs %+v", i, a.Entries[i], b.Entries[i])
		}
	}
}

func TestQueryHitAndNearest(t *testing.T) {
	ix, err := Build(sampleTimeline())
	if err != nil {
		t.Fatal(err)
	}
	// 精确命中。
	res, err := ix.Query(150)
	if err != nil || !res.Hit || res.Error != 0 {
		t.Fatalf("精确命中异常: %+v err=%v", res, err)
	}
	// 未命中：170 距 150 为 20、距 200 为 30，应返回 150。
	res, _ = ix.Query(170)
	if res.Hit || res.Entry.PTS != 150 || res.Error != 20 {
		t.Fatalf("最近关键帧选择错误: %+v", res)
	}
	// 等距取靠前：175 距 150/200 均为 25。
	res, _ = ix.Query(175)
	if res.Entry.PTS != 150 {
		t.Fatalf("等距应取靠前关键帧: %+v", res)
	}
}

func TestQueryOutOfRange(t *testing.T) {
	ix, err := Build(sampleTimeline())
	if err != nil {
		t.Fatal(err)
	}
	res, err := ix.Query(1000)
	if err != nil || !res.OutOfRange || res.Entry.PTS != 600 || res.Error != 400 {
		t.Fatalf("尾部越界处理错误: %+v err=%v", res, err)
	}
	res, _ = ix.Query(-50)
	if !res.OutOfRange || res.Entry.PTS != 100 || res.Error != 150 {
		t.Fatalf("头部越界处理错误: %+v", res)
	}
}

func TestHitRate(t *testing.T) {
	ix, _ := Build(sampleTimeline())
	rate, err := ix.HitRate([]int64{100, 200, 300, 170})
	if err != nil {
		t.Fatal(err)
	}
	if rate != 0.75 {
		t.Fatalf("命中率错误: %v", rate)
	}
}
