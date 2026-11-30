// Package index 在剪辑与转场边界重建可随机访问的关键帧索引。
package index

import (
	"sort"

	"medialine/internal/timeline"
)

// Entry 是时间线上的一个关键帧索引项（时间轴绝对位置）。
type Entry struct {
	// PTS 为统一时间基准下的绝对 ticks。
	PTS int64
	// TrackID / ClipID 定位关键帧所属片段。
	TrackID string
	ClipID  string
	// Kind 为 "clip" 或 "boundary"（剪辑/转场边界强制关键帧）。
	Kind string
}

// Index 是确定性排序后的关键帧索引。
type Index struct {
	Entries []Entry
}

// 边界关键帧标记。
const (
	KindClip     = "clip"
	KindBoundary = "boundary"
)

// Build 消费修复后的时间线，在每个剪辑关键帧及剪辑/转场边界重建索引。
// 边界（剪辑起点、转场起止）强制生成可随机访问关键帧。
func Build(tl *timeline.Timeline) (*Index, error) {
	var entries []Entry
	for ti := range tl.Tracks {
		tr := &tl.Tracks[ti]
		for ci := range tr.Clips {
			c := &tr.Clips[ci]
			if c.Start < 0 || c.End < c.Start {
				return nil, timeline.NewInputError(tr.ID, c.ID, "索引构建遇到非法剪辑边界")
			}
			// 剪辑起点与终点均为边界关键帧。
			entries = append(entries, Entry{PTS: c.Start, TrackID: tr.ID, ClipID: c.ID, Kind: KindBoundary})
			for _, off := range c.Keyframes {
				pts := c.Start + off
				if pts > c.End {
					return nil, timeline.NewInputError(tr.ID, c.ID, "关键帧绝对位置 %d 越过剪辑终点", pts)
				}
				// 与边界重合的偏移不重复登记。
				if pts == c.Start {
					continue
				}
				entries = append(entries, Entry{PTS: pts, TrackID: tr.ID, ClipID: c.ID, Kind: KindClip})
			}
			entries = append(entries, Entry{PTS: c.End, TrackID: tr.ID, ClipID: c.ID, Kind: KindBoundary})
		}
		for xi := range tr.Transitions {
			x := &tr.Transitions[xi]
			entries = append(entries,
				Entry{PTS: x.Start, TrackID: tr.ID, ClipID: x.ID, Kind: KindBoundary},
				Entry{PTS: x.End, TrackID: tr.ID, ClipID: x.ID, Kind: KindBoundary})
		}
	}
	// 确定性排序：PTS 优先，其次轨道、片段、类型。
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.PTS != b.PTS {
			return a.PTS < b.PTS
		}
		if a.TrackID != b.TrackID {
			return a.TrackID < b.TrackID
		}
		if a.ClipID != b.ClipID {
			return a.ClipID < b.ClipID
		}
		return a.Kind < b.Kind
	})
	return &Index{Entries: dedup(entries)}, nil
}

// dedup 去除完全相同的索引项（边界与关键帧可能重合）。
func dedup(in []Entry) []Entry {
	if len(in) == 0 {
		return in
	}
	out := in[:1]
	for i := 1; i < len(in); i++ {
		if in[i] != out[len(out)-1] {
			out = append(out, in[i])
		}
	}
	return out
}

// Len 返回索引项数量。
func (ix *Index) Len() int { return len(ix.Entries) }
