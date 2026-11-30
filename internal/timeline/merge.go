package timeline

import (
	"sort"

	"archive/internal/clock"
)

// Event 为时间轴上的对齐事件（字幕、音频或帧事件），
// 所有轨道共用同一有理数时基。
type Event struct {
	Track string
	Kind  string // subtitle / audio / frame
	Start clock.Rational
	End   clock.Rational
	Text  string
	Seq   int64 // 源内序号，用于丢事件空洞检测
	Pos   SourcePos
}

// MinCueDuration 截断事件恢复时的最小时长（40ms）。
var MinCueDuration = clock.New(1, 25)

// Merge 将多轨事件合并到同一时间轴：
//   - 重复事件（同轨、同起点、同文本）去重并记录；
//   - 截断事件（End<=Start）钳制到最小时长并记录；
//   - 同轨重叠事件钳制前一事件终点并记录；
//   - 期望轨道缺失时记录 missing_track，不阻断其他轨道。
//
// 返回按 (Start, Track, Seq) 排序的事件流与全部异常记录。
func Merge(tracks map[string][]Event, expectTracks []string) ([]Event, []Issue) {
	var issues []Issue
	for _, t := range expectTracks {
		if _, ok := tracks[t]; !ok {
			issues = append(issues, Issue{
				Kind:      KindMissingTrack,
				Pos:       SourcePos{Track: t, Frame: -1},
				Msg:       "期望轨道缺失，跳过该轨",
				Recovered: true,
			})
		}
	}

	names := make([]string, 0, len(tracks))
	for name := range tracks {
		names = append(names, name)
	}
	sort.Strings(names)

	var all []Event
	seen := make(map[string]struct{})
	for _, track := range names {
		evs := append([]Event(nil), tracks[track]...)
		sort.SliceStable(evs, func(i, j int) bool {
			if c := evs[i].Start.Cmp(evs[j].Start); c != 0 {
				return c < 0
			}
			return evs[i].Seq < evs[j].Seq
		})
		lastIdx := -1 // all 中该轨上一事件的下标
		var prevSeq int64
		for _, ev := range evs {
			key := track + "|" + ev.Start.String() + "|" + ev.Text
			if _, dup := seen[key]; dup {
				issues = append(issues, Issue{Kind: KindDuplicate, Pos: ev.Pos,
					Msg: "重复事件已去重", Recovered: true})
				continue
			}
			seen[key] = struct{}{}
			if prevSeq != 0 && ev.Seq > prevSeq+1 {
				issues = append(issues, Issue{Kind: KindDropped, Pos: ev.Pos,
					Msg: "检测到事件序号空洞，已按缺失恢复", Recovered: true})
			}
			prevSeq = ev.Seq
			if ev.End.Cmp(ev.Start) <= 0 {
				issues = append(issues, Issue{Kind: KindTruncated, Pos: ev.Pos,
					Msg: "终点不晚于起点，钳制到最小时长", Recovered: true})
				ev.End = ev.Start.Add(MinCueDuration)
			}
			if lastIdx >= 0 && ev.Start.Cmp(all[lastIdx].End) < 0 {
				issues = append(issues, Issue{Kind: KindOverlap, Pos: ev.Pos,
					Msg: "同轨重叠，钳制前一事件终点", Recovered: true})
				all[lastIdx].End = ev.Start
				if all[lastIdx].End.Cmp(all[lastIdx].Start) <= 0 {
					all[lastIdx].End = all[lastIdx].Start.Add(MinCueDuration)
				}
			}
			all = append(all, ev)
			lastIdx = len(all) - 1
		}
	}

	sort.SliceStable(all, func(i, j int) bool {
		if c := all[i].Start.Cmp(all[j].Start); c != 0 {
			return c < 0
		}
		if all[i].Track != all[j].Track {
			return all[i].Track < all[j].Track
		}
		return all[i].Seq < all[j].Seq
	})
	return all, issues
}
