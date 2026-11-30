package graph

import (
	"medialine/internal/timeline"
	"testing"
)

func TestOrderTopological(t *testing.T) {
	tl := &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: 90000},
		Tracks: []timeline.Track{
			{ID: "v2", Kind: timeline.KindVideo, DependsOn: []string{"v1"}},
			{ID: "v1", Kind: timeline.KindVideo},
			{ID: "a1", Kind: timeline.KindAudio, SampleRate: 48000, Layout: "stereo"},
		},
	}
	order, err := Order(tl)
	if err != nil {
		t.Fatalf("order: %v", err)
	}
	pos := map[string]int{}
	for i, n := range order {
		pos[n.TrackID] = i
	}
	if !(pos["v1"] < pos["v2"]) {
		t.Fatalf("拓扑顺序错误: %+v", order)
	}
}

func TestOrderStableAmongIndependent(t *testing.T) {
	tl := &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: 90000},
		Tracks: []timeline.Track{
			{ID: "a1", Kind: timeline.KindAudio, SampleRate: 48000, Layout: "stereo"},
			{ID: "a2", Kind: timeline.KindAudio, SampleRate: 48000, Layout: "mono"},
			{ID: "v1", Kind: timeline.KindVideo},
		},
	}
	order, err := Order(tl)
	if err != nil {
		t.Fatalf("order: %v", err)
	}
	got := []string{order[0].TrackID, order[1].TrackID, order[2].TrackID}
	want := []string{"a1", "a2", "v1"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("独立节点未保留输入顺序，got=%v want=%v", got, want)
		}
	}
}

func TestOrderRejectsMissingEdge(t *testing.T) {
	tl := &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: 90000},
		Tracks: []timeline.Track{
			{ID: "v1", Kind: timeline.KindVideo, DependsOn: []string{"ghost"}},
		},
	}
	_, err := Order(tl)
	if err == nil || timeline.IsInternal(err) {
		t.Fatalf("期望缺边输入错误，得到 %v", err)
	}
	if e, ok := err.(*timeline.Error); !ok || e.Node != "ghost" {
		t.Fatalf("错误未报告缺失节点: %v", err)
	}
}

func TestOrderRejectsCycle(t *testing.T) {
	tl := &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: 90000},
		Tracks: []timeline.Track{
			{ID: "a", Kind: timeline.KindVideo, DependsOn: []string{"c"}},
			{ID: "b", Kind: timeline.KindVideo, DependsOn: []string{"a"}},
			{ID: "c", Kind: timeline.KindVideo, DependsOn: []string{"b"}},
		},
	}
	_, err := Order(tl)
	if err == nil || timeline.IsInternal(err) {
		t.Fatalf("期望环路输入错误，得到 %v", err)
	}
}
