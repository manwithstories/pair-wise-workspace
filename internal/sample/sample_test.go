package sample

import (
	"testing"

	"medialine/internal/timeline"
)

func TestBuildAllDeterministic(t *testing.T) {
	a := BuildAll(17)
	b := BuildAll(17)
	if len(a) != 4 || len(b) != 4 {
		t.Fatalf("应生成四类异常，得到 %d", len(a))
	}
	for i := range a {
		data1, _ := timeline.Marshal(a[i].Timeline)
		data2, _ := timeline.Marshal(b[i].Timeline)
		if string(data1) != string(data2) {
			t.Fatalf("数据集 %s 同种子不确定", a[i].Fault)
		}
		if a[i].Name == "" || len(a[i].Queries) == 0 {
			t.Fatalf("数据集 %s 缺少名称或查询点", a[i].Fault)
		}
	}
}

func TestBuildAllValidates(t *testing.T) {
	for _, ds := range BuildAll(17) {
		if err := timeline.Validate(ds.Timeline); err != nil {
			t.Fatalf("数据集 %s 未通过校验: %v", ds.Fault, err)
		}
	}
}

func TestFaultRecoverability(t *testing.T) {
	datasets := BuildAll(17)
	recoverable, failing := 0, 0
	for _, ds := range datasets {
		if ds.Recoverable {
			recoverable++
		} else {
			failing++
		}
	}
	if recoverable != 3 || failing != 1 {
		t.Fatalf("期望 3 可恢复/1 失败，得到 %d/%d", recoverable, failing)
	}
	// 唯一失败样例应为色彩冲突。
	for _, ds := range datasets {
		if !ds.Recoverable && ds.Fault != FaultColor {
			t.Fatalf("唯一失败样例应为色彩冲突，得到 %s", ds.Fault)
		}
	}
}

func TestSegmentCountPerDataset(t *testing.T) {
	for _, ds := range BuildAll(17) {
		segs := 0
		for i := range ds.Timeline.Tracks {
			tr := &ds.Timeline.Tracks[i]
			segs += len(tr.Clips) + len(tr.Transitions)
		}
		if segs != segmentsPerDataset {
			t.Fatalf("数据集 %s 片段数=%d，期望 %d", ds.Fault, segs, segmentsPerDataset)
		}
	}
}

func TestFaultsActuallyInjected(t *testing.T) {
	datasets := BuildAll(17)
	byFault := map[Fault]Dataset{}
	for _, ds := range datasets {
		byFault[ds.Fault] = ds
	}
	// 乱序重复：存在 Dup 包。
	var dup int
	for _, p := range byFault[FaultReorderDup].Packets[mainTrackID("rd")] {
		if p.Dup {
			dup++
		}
	}
	if dup == 0 {
		t.Fatal("乱序重复样例未注入 Dup 包")
	}
	// 回绕：存在接近 WrapMod 的 PTS 与低 PTS 并存。
	wrap := byFault[FaultWrap].Packets[mainTrackID("wr")]
	hasHigh, hasLow := false, false
	for _, p := range wrap {
		if p.PTS > timeline.WrapMod/2 {
			hasHigh = true
		}
		if p.PTS < timeline.WrapMod/4 {
			hasLow = true
		}
	}
	if !hasHigh || !hasLow {
		t.Fatal("回绕样例未同时包含周期边界与回绕后低 PTS")
	}
	// 跨剪辑点：存在 Cross 标记。
	var cross int
	for _, p := range byFault[FaultCrossClip].Packets[mainTrackID("cc")] {
		if p.Cross {
			cross++
		}
	}
	if cross == 0 {
		t.Fatal("跨剪辑点样例未注入 Cross 包")
	}
}
