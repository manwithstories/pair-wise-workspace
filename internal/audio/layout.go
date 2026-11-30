// Package audio 规范多声道布局与采样率。
package audio

import (
	"medialine/internal/timeline"
)

// ChannelLayout 描述具名声道布局及其标准声道顺序。
type ChannelLayout struct {
	Name     string
	Channels int
	Order    []string
}

// 已知布局；未知布局不会被静默重映射。
var knownLayouts = map[string]ChannelLayout{
	"mono":   {"mono", 1, []string{"C"}},
	"stereo": {"stereo", 2, []string{"L", "R"}},
	"5.1":    {"5.1", 6, []string{"L", "R", "C", "LFE", "BL", "BR"}},
	"7.1":    {"7.1", 8, []string{"L", "R", "C", "LFE", "BL", "BR", "SL", "SR"}},
}

// LookupLayout 查询已知布局，未知返回 false。
func LookupLayout(name string) (ChannelLayout, bool) {
	l, ok := knownLayouts[name]
	return l, ok
}

// Target 声明规范化目标布局与采样率。
type Target struct {
	Layout string
	Rate   int
}

// NormalizedTrack 是单条音频轨的规范化结论。
type NormalizedTrack struct {
	TrackID   string
	SrcLayout string
	DstLayout string
	SrcRate   int
	DstRate   int
	// Degraded 为 true 时保留原轨、未做重映射（未知布局等）。
	Degraded bool
	Reason   string
}

// NormalizeTrack 把单条音频轨规范到声明目标。
// 未知布局：保留原轨并标记降级，禁止静默重映射。
func NormalizeTrack(tr *timeline.Track, target Target) (NormalizedTrack, error) {
	if tr.Kind != timeline.KindAudio {
		return NormalizedTrack{}, timeline.NewInternalError(tr.ID, "", "非音频轨进入音频规范化")
	}
	res := NormalizedTrack{
		TrackID:   tr.ID,
		SrcLayout: tr.Layout,
		DstLayout: tr.Layout,
		SrcRate:   tr.SampleRate,
		DstRate:   tr.SampleRate,
	}
	if _, ok := LookupLayout(tr.Layout); !ok {
		res.Degraded = true
		res.Reason = "未知声道布局 " + tr.Layout + "，保留原轨且不做重映射"
		return res, nil
	}
	dstLayout, ok := LookupLayout(target.Layout)
	if !ok {
		return res, timeline.NewInputError(tr.ID, "", "规范化目标布局未知: %q", target.Layout)
	}
	if target.Rate < timeline.MinSampleRate || target.Rate > timeline.MaxSampleRate {
		return res, timeline.NewInputError(tr.ID, "", "目标采样率 %d 越界", target.Rate)
	}
	if dstLayout.Channels != mustChannels(tr.Layout) {
		// 布局间下混/上混属于显式重映射，只允许在已知布局间按声明目标进行。
		res.DstLayout = dstLayout.Name
	}
	res.DstRate = target.Rate
	return res, nil
}

func mustChannels(name string) int {
	l, ok := LookupLayout(name)
	if !ok {
		return 0
	}
	return l.Channels
}

// ResampleFrames 按采样率比例换算帧数（四舍五入），检测整数溢出。
func ResampleFrames(frames int64, srcRate, dstRate int) (int64, error) {
	if frames < 0 || srcRate <= 0 || dstRate <= 0 {
		return 0, timeline.NewInputError("", "", "重采样参数非法: frames=%d rates=%d/%d",
			frames, srcRate, dstRate)
	}
	prod, overflow := mul64(frames, int64(dstRate))
	if overflow {
		return 0, timeline.NewInputError("", "", "重采样乘积整数溢出")
	}
	return (prod + int64(srcRate)/2) / int64(srcRate), nil
}

func mul64(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, false
	}
	// 同号结果为正、异号为负；用除法逆校验检测溢出。
	res := a * b
	if res/b != a {
		return 0, true
	}
	return res, false
}
