package timeline

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
)

// Parse 从 JSON 解析时间线并执行结构校验。
// 非零起始时间合法；轨道顺序、剪辑边界按输入保留。
func Parse(r io.Reader) (*Timeline, error) {
	var tl Timeline
	dec := json.NewDecoder(r)
	if err := dec.Decode(&tl); err != nil {
		return nil, NewInputError("", "", "解码时间线失败: %v", err)
	}
	if err := Validate(&tl); err != nil {
		return nil, err
	}
	return &tl, nil
}

// Validate 校验时间线结构与取值边界，拒绝整数溢出和非法区间。
func Validate(tl *Timeline) error {
	if tl.TimeBase.Rate <= 0 {
		return NewInputError("", "time_base", "时间基准 rate 必须为正数")
	}
	n := len(tl.Tracks)
	if n == 0 {
		return NewInputError("", "tracks", "至少需要一条轨道")
	}
	if n > MaxTracks {
		return NewInputError("", "tracks", "轨道数 %d 超出上限 %d", n, MaxTracks)
	}
	seen := make(map[string]bool, n)
	for ti := range tl.Tracks {
		tr := &tl.Tracks[ti]
		if tr.ID == "" {
			return NewInputError("", "tracks", "第 %d 条轨道缺少 ID", ti)
		}
		if seen[tr.ID] {
			return NewInputError(tr.ID, "", "轨道 ID 重复")
		}
		seen[tr.ID] = true
		switch tr.Kind {
		case KindVideo, KindAudio:
		default:
			return NewInputError(tr.ID, "", "未知轨道种类 %q", tr.Kind)
		}
		if tr.Kind == KindAudio {
			if tr.SampleRate < MinSampleRate || tr.SampleRate > MaxSampleRate {
				return NewInputError(tr.ID, "", "采样率 %d 超出允许范围 %d-%d Hz",
					tr.SampleRate, MinSampleRate, MaxSampleRate)
			}
			if tr.Layout == "" {
				return NewInputError(tr.ID, "", "音频轨缺少声道布局声明")
			}
		}
		if err := validateClips(tr); err != nil {
			return err
		}
		if err := validateTransitions(tr); err != nil {
			return err
		}
	}
	return nil
}

func validateClips(tr *Track) error {
	clipIDs := make(map[string]bool, len(tr.Clips))
	for ci := range tr.Clips {
		c := &tr.Clips[ci]
		if c.ID == "" {
			return NewInputError(tr.ID, "", "第 %d 个剪辑缺少 ID", ci)
		}
		if clipIDs[c.ID] {
			return NewInputError(tr.ID, c.ID, "剪辑 ID 重复")
		}
		clipIDs[c.ID] = true
		if c.Start < 0 || c.End <= c.Start {
			return NewInputError(tr.ID, c.ID, "非法剪辑边界 [%d,%d)", c.Start, c.End)
		}
		if c.End > math.MaxInt64 {
			return NewInputError(tr.ID, c.ID, "剪辑边界整数溢出")
		}
		span := c.End - c.Start // End>Start 且均 <= MaxInt64，减法安全
		for _, kf := range c.Keyframes {
			if kf < 0 || kf > span {
				return NewInputError(tr.ID, c.ID, "关键帧偏移 %d 越出剪辑跨度 %d", kf, span)
			}
		}
	}
	return nil
}

func validateTransitions(tr *Track) error {
	clipSet := make(map[string]bool, len(tr.Clips))
	for i := range tr.Clips {
		clipSet[tr.Clips[i].ID] = true
	}
	for xi := range tr.Transitions {
		x := &tr.Transitions[xi]
		if x.ID == "" {
			return NewInputError(tr.ID, "", "第 %d 个转场缺少 ID", xi)
		}
		if !clipSet[x.FromClip] || !clipSet[x.ToClip] {
			return NewInputError(tr.ID, x.ID, "转场引用了不存在的剪辑 %q -> %q",
				x.FromClip, x.ToClip)
		}
		if x.Start < 0 || x.End <= x.Start || x.End > math.MaxInt64 {
			return NewInputError(tr.ID, x.ID, "非法转场边界 [%d,%d)", x.Start, x.End)
		}
	}
	return nil
}

// Marshal 以确定性格式序列化时间线（无多余空白，字段顺序由结构体决定）。
func Marshal(tl *Timeline) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(tl); err != nil {
		return nil, NewInternalError("", "", "序列化时间线失败: %v", err)
	}
	return buf.Bytes(), nil
}

// Roundtrip 序列化后再解析，校验往返过程保留轨道顺序与剪辑边界。
// 返回重新解析得到的时间线。
func Roundtrip(tl *Timeline) (*Timeline, error) {
	data, err := Marshal(tl)
	if err != nil {
		return nil, err
	}
	got, err := Parse(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if err := assertSameShape(tl, got); err != nil {
		return nil, err
	}
	return got, nil
}

func assertSameShape(want, got *Timeline) error {
	if want.TimeBase != got.TimeBase || len(want.Tracks) != len(got.Tracks) {
		return NewInternalError("", "", "往返序列化改变了时间基准或轨道数")
	}
	for i := range want.Tracks {
		w, g := &want.Tracks[i], &got.Tracks[i]
		if w.ID != g.ID || len(w.Clips) != len(g.Clips) || len(w.Transitions) != len(g.Transitions) {
			return NewInternalError(w.ID, "", "往返序列化改变了轨道顺序或片段数")
		}
		for j := range w.Clips {
			wc, gc := &w.Clips[j], &g.Clips[j]
			if wc.ID != gc.ID || wc.Start != gc.Start || wc.End != gc.End {
				return NewInputError(w.ID, wc.ID, "往返序列化丢失剪辑边界")
			}
		}
		for j := range w.Transitions {
			wx, gx := &w.Transitions[j], &g.Transitions[j]
			if wx.ID != gx.ID || wx.Start != gx.Start || wx.End != gx.End {
				return NewInputError(w.ID, wx.ID, "往返序列化丢失转场边界")
			}
		}
	}
	return nil
}
