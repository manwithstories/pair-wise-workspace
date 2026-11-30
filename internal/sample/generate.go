// Package sample 以确定性种子自生成多轨时间线与四类异常样例，不引用外部文件。
package sample

import (
	"medialine/internal/audio"
	"medialine/internal/pipeline"
	"medialine/internal/timeline"
)

// Fault 标识四类异常样例。
type Fault string

// 四类异常。
const (
	FaultReorderDup Fault = "reorder_dup"    // 乱序重复包
	FaultWrap       Fault = "wrap"           // 时间戳回绕
	FaultCrossClip  Fault = "cross_clip"     // 采样块跨剪辑点
	FaultColor      Fault = "color_conflict" // 冲突色彩元数据
)

// AllFaults 为四类异常的固定顺序。
var AllFaults = []Fault{FaultReorderDup, FaultWrap, FaultCrossClip, FaultColor}

// Dataset 是一个异常样例的完整输入。
type Dataset struct {
	Name        string
	Fault       Fault
	Recoverable bool // 该样例是否可被流水线恢复
	Timeline    *timeline.Timeline
	Packets     pipeline.PacketMap
	Target      audio.Target
	// Queries 为随机访问查询点（绝对 ticks）。
	Queries []int64
}

const (
	tbRate   int64 = 90000
	rateHz         = 48000
	clipStep int64 = 300000 // 每个剪辑跨度（约 3.33s @90kHz）
)

// 单数据集片段预算：主视频轨 2 剪辑 + 1 转场 = 3，音频轨 1 剪辑 = 1，共 4。
// 3 个可恢复批次 × 4 = 12，对应验收 segments=12 / hash_match=12/12。
const segmentsPerDataset = 4

// BuildAll 以种子生成四类异常样例。种子决定剪辑边界抖动与包时间戳扰动。
func BuildAll(seed int64) []Dataset {
	return []Dataset{
		buildReorderDup(seed),
		buildWrap(seed),
		buildCrossClip(seed),
		buildColorConflict(seed),
	}
}

// baseTimeline 构造 2 视频轨 + 1 音频轨的确定性骨架。
// 主视频轨承载 2 剪辑与 1 转场（含全部包与色彩冲突点）；
// 叠加视频轨无剪辑，仅声明对主轨的依赖，用于演示色彩上游继承；
// 音频轨 1 剪辑用于布局/采样率规范化。合计 4 个可哈希片段。
func baseTimeline(seed int64, tag string) *timeline.Timeline {
	rng := newRNG(seed)
	tl := &timeline.Timeline{TimeBase: timeline.TimeBase{Rate: tbRate}}
	var base int64 = 90000 // 非零起始时间
	kf := []int64{0, clipStep / 3, 2 * clipStep / 3}

	c0Start := base
	c0End := base + clipStep - int64(rng.Intn(9000))
	c1Start := base + clipStep
	c1End := c1Start + clipStep - int64(rng.Intn(9000))
	mainClips := []timeline.Clip{
		{ID: clipID(tag, "c", 0), Start: c0Start, End: c0End, Source: srcName(tag, "main", 0), Keyframes: kf},
		{ID: clipID(tag, "c", 1), Start: c1Start, End: c1End, Source: srcName(tag, "main", 1), Keyframes: kf},
	}
	// 转场落在两个剪辑之间，并收紧前一剪辑终点。
	mainClips[0].End = mainClips[1].Start - 6000
	mainTrans := []timeline.Transition{{
		ID: "xm-" + tag + "-0", FromClip: mainClips[0].ID, ToClip: mainClips[1].ID,
		Start: mainClips[0].End, End: mainClips[1].Start,
	}}
	a1Clips := []timeline.Clip{
		{ID: clipID(tag, "a1", 0), Start: c0Start, End: c1End, Source: srcName(tag, "a1", 0)},
	}
	tl.Tracks = []timeline.Track{
		{
			ID: "v-main-" + tag, Kind: timeline.KindVideo, Priority: 10,
			Clips: mainClips, Transitions: mainTrans,
		},
		// 无剪辑的叠加轨：色彩字段全部从主轨继承，体现依赖图与上游继承。
		{ID: "v-ov-" + tag, Kind: timeline.KindVideo, Priority: 5, DependsOn: []string{"v-main-" + tag}},
		{ID: "a1-" + tag, Kind: timeline.KindAudio, Priority: 1, SampleRate: rateHz, Layout: "stereo",
			Clips: a1Clips},
	}
	return tl
}

func clipID(tag, kind string, i int) string {
	return tag + "-" + kind + "-" + itoa(i)
}

func srcName(tag, kind string, i int) string {
	return "src-" + tag + "-" + kind + "-" + itoa(i)
}

// itoa 是无需 strconv 的非负整数转字符串（样例标识专用）。
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for v > 0 {
		pos--
		buf[pos] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[pos:])
}

func defaultTarget() audio.Target {
	return audio.Target{Layout: "stereo", Rate: 48000}
}
