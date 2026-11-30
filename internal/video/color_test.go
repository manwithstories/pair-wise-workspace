package video

import (
	"medialine/internal/graph"
	"medialine/internal/timeline"
	"testing"
)

func vTrack(id string, pri int, deps []string, clips ...timeline.Clip) timeline.Track {
	return timeline.Track{ID: id, Kind: timeline.KindVideo, Priority: pri, DependsOn: deps, Clips: clips}
}

func colorMeta(range_, prim, transfer string) timeline.ColorMeta {
	return timeline.ColorMeta{Range: range_, Primaries: prim, Transfer: transfer}
}

func buildOrder(t *testing.T, tl *timeline.Timeline) []graph.Node {
	t.Helper()
	order, err := graph.Order(tl)
	if err != nil {
		t.Fatalf("order: %v", err)
	}
	return order
}

func TestResolveInheritanceAndPriority(t *testing.T) {
	tl := &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: 90000},
		Tracks: []timeline.Track{
			vTrack("main", 10, nil,
				timeline.Clip{ID: "m1", Start: 0, End: 90, Color: colorMeta("limited", "bt709", "sdr")}),
			vTrack("overlay", 15, []string{"main"},
				// 仅声明 transfer，其余字段须从 main 继承；
				// 本字段经更高优先级在冲突中胜出。
				timeline.Clip{ID: "o1", Start: 0, End: 45, Color: colorMeta("", "", "hlg")}),
		},
	}
	res, err := ResolveColors(tl, buildOrder(t, tl))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	ov := res["overlay"]
	if ov.Meta.Range != "limited" || ov.Meta.Primaries != "bt709" || ov.Meta.Transfer != "hlg" {
		t.Fatalf("上游继承失败: %+v", ov.Meta)
	}
	if ov.Sources["range"] != "main" || ov.Sources["transfer"] != "overlay" {
		t.Fatalf("来源追溯错误: %+v", ov.Sources)
	}
}

func TestResolveConflictByPriority(t *testing.T) {
	tl := &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: 90000},
		Tracks: []timeline.Track{
			vTrack("low", 1, nil,
				timeline.Clip{ID: "l1", Start: 0, End: 90, Color: colorMeta("full", "bt709", "sdr")}),
			vTrack("high", 9, []string{"low"},
				timeline.Clip{ID: "h1", Start: 0, End: 90, Color: colorMeta("limited", "bt2020", "pq")}),
		},
	}
	res, err := ResolveColors(tl, buildOrder(t, tl))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := res["high"].Meta; got.Range != "limited" || got.Primaries != "bt2020" {
		t.Fatalf("高优先级应胜出: %+v", got)
	}
}

func TestResolveNoValidSource(t *testing.T) {
	tl := &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: 90000},
		Tracks: []timeline.Track{
			vTrack("v1", 1, []string{"v2"}, timeline.Clip{ID: "c1", Start: 0, End: 90}),
			vTrack("v2", 1, nil, timeline.Clip{ID: "c2", Start: 0, End: 90}),
		},
	}
	if _, err := ResolveColors(tl, buildOrder(t, tl)); err == nil || timeline.IsInternal(err) {
		t.Fatalf("无有效来源应返回输入类错误，得到 %v", err)
	}
}

func TestResolveRejectsInTrackConflict(t *testing.T) {
	tl := &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: 90000},
		Tracks: []timeline.Track{
			vTrack("v1", 1, nil,
				timeline.Clip{ID: "c1", Start: 0, End: 45, Color: colorMeta("limited", "", "")},
				timeline.Clip{ID: "c2", Start: 45, End: 90, Color: colorMeta("full", "", "")}),
		},
	}
	if _, err := ResolveColors(tl, buildOrder(t, tl)); err == nil || timeline.IsInternal(err) {
		t.Fatalf("同轨元数据冲突应返回输入类错误，得到 %v", err)
	}
}
