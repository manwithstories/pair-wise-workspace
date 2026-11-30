package timeline

import (
	"testing"

	"archive/internal/clock"
)

func ev(track, text string, start, end, seq int64) Event {
	return Event{
		Track: track, Kind: "subtitle", Text: text, Seq: seq,
		Start: clock.New(start, 1), End: clock.New(end, 1),
		Pos: SourcePos{File: track + ".srt", Track: track, Frame: -1},
	}
}

func TestMergeSortedAndDedup(t *testing.T) {
	tracks := map[string][]Event{
		"b": {ev("b", "x", 4, 5, 1), ev("b", "x", 4, 5, 1)}, // 完全重复
		"a": {ev("a", "y", 1, 2, 1)},
	}
	all, issues := Merge(tracks, []string{"a", "b"})
	if len(all) != 2 {
		t.Fatalf("events=%d", len(all))
	}
	if all[0].Track != "a" || all[1].Track != "b" {
		t.Fatalf("order: %v %v", all[0].Track, all[1].Track)
	}
	found := false
	for _, is := range issues {
		if is.Kind == KindDuplicate && is.Recovered {
			found = true
		}
	}
	if !found {
		t.Fatal("应记录 duplicate 且已恢复")
	}
}

func TestMergeTruncatedClamped(t *testing.T) {
	tracks := map[string][]Event{"t": {ev("t", "bad", 3, 3, 1)}}
	all, issues := Merge(tracks, []string{"t"})
	if len(all) != 1 {
		t.Fatalf("events=%d", len(all))
	}
	want := clock.New(3, 1).Add(MinCueDuration)
	if all[0].End != want {
		t.Fatalf("end=%v want %v", all[0].End, want)
	}
	if issues[0].Kind != KindTruncated || !issues[0].Recovered {
		t.Fatalf("issue=%v", issues[0])
	}
}

func TestMergeOverlapClamped(t *testing.T) {
	tracks := map[string][]Event{"t": {
		ev("t", "first", 1, 5, 1),
		ev("t", "second", 3, 6, 2),
	}}
	all, issues := Merge(tracks, []string{"t"})
	if len(all) != 2 {
		t.Fatalf("events=%d", len(all))
	}
	if all[0].End != clock.New(3, 1) {
		t.Fatalf("前一事件终点应钳制到 3, got %v", all[0].End)
	}
	if issues[0].Kind != KindOverlap {
		t.Fatalf("issue=%v", issues[0])
	}
}

func TestMergeMissingTrack(t *testing.T) {
	all, issues := Merge(map[string][]Event{"a": {ev("a", "x", 1, 2, 1)}}, []string{"a", "lost"})
	if len(all) != 1 {
		t.Fatalf("events=%d", len(all))
	}
	found := false
	for _, is := range issues {
		if is.Kind == KindMissingTrack && is.Pos.Track == "lost" && is.Recovered {
			found = true
		}
	}
	if !found {
		t.Fatal("应记录 missing_track")
	}
}

func TestMergeDroppedGap(t *testing.T) {
	tracks := map[string][]Event{"t": {
		ev("t", "a", 1, 2, 1),
		ev("t", "c", 3, 4, 4), // 序号 2、3 丢失
	}}
	_, issues := Merge(tracks, []string{"t"})
	found := false
	for _, is := range issues {
		if is.Kind == KindDropped && is.Recovered {
			found = true
		}
	}
	if !found {
		t.Fatal("应检测序号空洞并记录 dropped")
	}
}
