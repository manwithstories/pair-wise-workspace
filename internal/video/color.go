// Package video 协调视频轨色彩元数据。
package video

import (
	"medialine/internal/graph"
	"medialine/internal/timeline"
)

// ResolvedColor 是单条轨道解析后的色彩元数据与来源追溯。
type ResolvedColor struct {
	TrackID string
	Meta    timeline.ColorMeta
	// Sources 记录每个字段最终取值的来源轨道 ID。
	Sources map[string]string
}

// colorField 描述一个可继承/仲裁的色彩字段。
type colorField struct {
	name string
	get  func(timeline.ColorMeta) string
}

var colorFields = []colorField{
	{"range", func(c timeline.ColorMeta) string { return c.Range }},
	{"primaries", func(c timeline.ColorMeta) string { return c.Primaries }},
	{"transfer", func(c timeline.ColorMeta) string { return c.Transfer }},
}

// ResolveColors 按拓扑顺序解析全部视频轨色彩元数据。
// 冲突按轨道优先级（高者胜，同优先级以拓扑靠前者胜）仲裁；
// 缺失字段从上游继承；循环依赖或无有效来源返回输入类错误。
func ResolveColors(tl *timeline.Timeline, order []graph.Node) (map[string]ResolvedColor, error) {
	if len(order) != len(tl.Tracks) {
		return nil, timeline.NewInputError("", "", "色彩解析收到不完整拓扑序（疑似依赖环路）")
	}
	priority := make(map[string]int, len(tl.Tracks))
	upstreams := make(map[string][]string, len(tl.Tracks))
	for i := range tl.Tracks {
		tr := &tl.Tracks[i]
		priority[tr.ID] = tr.Priority
		upstreams[tr.ID] = tr.DependsOn
	}

	resolved := make(map[string]ResolvedColor, len(tl.Tracks))
	topoPos := make(map[string]int, len(order))
	for i, n := range order {
		topoPos[n.TrackID] = i
		tr := tl.Track(n.TrackID)
		if tr == nil {
			return nil, timeline.NewInternalError(n.TrackID, "", "拓扑序引用了不存在的轨道")
		}
		if tr.Kind != timeline.KindVideo {
			continue // 仅视频轨承载色彩元数据
		}
		own, err := ownColor(tr)
		if err != nil {
			return nil, err
		}
		rc := ResolvedColor{TrackID: tr.ID, Sources: map[string]string{}}
		for _, f := range colorFields {
			val, src := resolveField(tr.ID, f, own, upstreams, resolved, priority, topoPos)
			if val == "" {
				return nil, timeline.NewInputError(tr.ID, "", "色彩字段 %s 无有效来源（本轨与上游均缺失）", f.name)
			}
			rc.Sources[f.name] = src
			switch f.name {
			case "range":
				rc.Meta.Range = val
			case "primaries":
				rc.Meta.Primaries = val
			case "transfer":
				rc.Meta.Transfer = val
			}
		}
		resolved[tr.ID] = rc
	}
	return resolved, nil
}

// ownColor 合并本轨各剪辑声明；同一字段在同轨内取值冲突属于元数据损坏。
func ownColor(tr *timeline.Track) (timeline.ColorMeta, error) {
	var merged timeline.ColorMeta
	srcClip := map[string]string{}
	for ci := range tr.Clips {
		c := &tr.Clips[ci]
		for _, f := range colorFields {
			v := f.get(c.Color)
			if v == "" {
				continue
			}
			existing := f.get(merged)
			if existing != "" && existing != v {
				return merged, timeline.NewInputError(tr.ID, c.ID,
					"色彩字段 %s 在同轨剪辑间冲突: %q vs %q", f.name, existing, v)
			}
			if existing == "" {
				setField(&merged, f.name, v)
				srcClip[f.name] = c.ID
			}
		}
	}
	return merged, nil
}

func resolveField(trackID string, f colorField, own timeline.ColorMeta,
	upstreams map[string][]string, resolved map[string]ResolvedColor,
	priority, topoPos map[string]int) (string, string) {
	type cand struct {
		val  string
		from string
		pri  int
		pos  int
	}
	var best cand
	have := false
	consider := func(v, from string) {
		if v == "" {
			return
		}
		c := cand{val: v, from: from, pri: priority[from], pos: topoPos[from]}
		if !have || c.pri > best.pri || (c.pri == best.pri && c.pos < best.pos) {
			best, have = c, true
		}
	}
	consider(f.get(own), trackID)
	for _, up := range upstreams[trackID] {
		if rc, ok := resolved[up]; ok {
			consider(f.get(rc.Meta), up)
		}
	}
	if !have {
		return "", ""
	}
	return best.val, best.from
}

func setField(c *timeline.ColorMeta, name, v string) {
	switch name {
	case "range":
		c.Range = v
	case "primaries":
		c.Primaries = v
	case "transfer":
		c.Transfer = v
	}
}
