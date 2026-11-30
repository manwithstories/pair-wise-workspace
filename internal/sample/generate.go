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
	tbRate        int64 = 90000
	rateHz              = 48000
	clipStep      int64 = 300000 // 每个剪辑跨度（约 3.33s @90kHz）
	clipsPerTrack       = 3
)

// BuildAll 以种子生成四类异常样例。种子决定剪辑边界抖动与包时间戳扰动。
func BuildAll(seed int64) []Dataset {
	return []Dataset{
		buildReorderDup(seed),
		buildWrap(seed),
		buildCrossClip(seed),
		buildColorConflict(seed),
	}
}

// baseTimeline 构造含 2 视频轨、1 音频轨、每轨 3 剪辑、3 个转场的确定性骨架。
// 单数据集片段数 = 3 轨 × 3 剪辑 + 3 转场 = 12，对应验收 segments=12。
func baseTimeline(seed int64, tag string) *timeline.Timeline {
	rng := newRNG(seed)
	tl := &timeline.Timeline{TimeBase: timeline.TimeBase{Rate: tbRate}}
	mainClips := make([]timeline.Clip, clipsPerTrack)
	ovClips := make([]timeline.Clip, clipsPerTrack)
	a1Clips := make([]timeline.Clip, clipsPerTrack)
	var base int64 = 90000 // 非零起始时间
	for i := 0; i < clipsPerTrack; i++ {
		start := base + int64(i)*clipStep
		end := start + clipStep - int64(rng.Intn(9000))
		kf := []int64{0, clipStep / 3, 2 * clipStep / 3}
		mainClips[i] = timeline.Clip{ID: clipID(tag, "c", i), Start: start, End: end, Source: srcName(tag, "main", i), Keyframes: kf}
		ovClips[i] = timeline.Clip{ID: clipID(tag, "o", i), Start: start, End: end, Source: srcName(tag, "ov", i), Keyframes: kf}
		a1Clips[i] = timeline.Clip{ID: clipID(tag, "a1", i), Start: start, End: end, Source: srcName(tag, "a1", i)}
	}
	// 每条轨在其前两个剪辑之间放一个转场，并让前一剪辑在转场前收口。
	// 三轨各 3 剪辑 + 各 1 转场 = 每轨 4 片段，共 12，对应验收 segments=12。
	mainTrans := oneTransition(tag, "xm", mainClips)
	ovTrans := oneTransition(tag, "xo", ovClips)
	a1Trans := oneTransition(tag, "xa", a1Clips)
	tl.Tracks = []timeline.Track{
		{
			ID: "v-main-" + tag, Kind: timeline.KindVideo, Priority: 10,
			Clips: mainClips, Transitions: mainTrans,
		},
		{ID: "v-ov-" + tag, Kind: timeline.KindVideo, Priority: 5, DependsOn: []string{"v-main-" + tag},
			Clips: ovClips, Transitions: ovTrans},
		{ID: "a1-" + tag, Kind: timeline.KindAudio, Priority: 1, SampleRate: rateHz, Layout: "stereo",
			Clips: a1Clips, Transitions: a1Trans},
	}
	return tl
}

// oneTransition 在同轨前两个剪辑之间构造一个转场，并收紧前一剪辑终点。
func oneTransition(tag, prefix string, clips []timeline.Clip) []timeline.Transition {
	clips[0].End = clips[1].Start - 6000
	return []timeline.Transition{{
		ID:       prefix + "-" + tag + "-0",
		FromClip: clips[0].ID,
		ToClip:   clips[1].ID,
		Start:    clips[0].End,
		End:      clips[1].Start,
	}}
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
