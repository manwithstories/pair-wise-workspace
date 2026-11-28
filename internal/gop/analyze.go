// Package gop 在 AVC 核验与时间线之上分析关键帧间隔并定位损坏区段。
package gop

import (
	"bcastq/internal/media"
)

// Sample 是 GOP 分析所需的逐样本输入（由上层媒体管线装配）。
type Sample struct {
	Idx       int
	IsSync    bool   // stss 声明且经 AVC 核验的同步帧
	HasIDR    bool   // 样本实际含 IDR NAL
	StartTick int64  // 公共时基起点
	EndTick   int64  // 公共时基终点
	FileStart int64  // 文件字节起点
	FileEnd   int64
	Missing   bool   // 样本无法从容器取齐（截断等）
	NALFault  bool   // 该样本存在 NAL 长度类故障
}

// Segment 是一个损坏区段：连续受影响样本合并而成的时间/字节范围。
type Segment struct {
	StartTick int64
	EndTick   int64
	FileStart int64
	FileEnd   int64
	Samples   []int
}

// Report 是单表示层的 GOP 分析结果。
type Report struct {
	KeyframeCount int
	GopMaxTick    int64 // 相邻同步帧最大间隔（公共时基刻度）
	GopMaxMillis  float64
	MissingCount  int
	DamagedTick   int64 // 损坏区段总时长（公共时基刻度，去重合并）
	DamagedMillis float64
	Segments      []Segment
}

// Analyze 计算关键帧最大间隔、缺样本数与损坏时长，并把损坏样本合并为
// 连续区段。输入样本按 Idx 升序；故障样本（缺失/NAL 故障/IDR 冲突）
// 及其所在 GOP 区间都会被标记。
func Analyze(samples []Sample, common media.Rat, idrConflictIdx map[int]bool) *Report {
	r := &Report{}
	if len(samples) == 0 {
		return r
	}
	var prevSync *Sample
	var damaged []bool = make([]bool, len(samples))
	for i := range samples {
		s := samples[i]
		if s.IsSync {
			r.KeyframeCount++
			if prevSync != nil {
				if gap := s.StartTick - prevSync.StartTick; gap > r.GopMaxTick {
					r.GopMaxTick = gap
				}
			}
			prevSync = &samples[i]
		}
		if s.Missing {
			r.MissingCount++
			damaged[i] = true
		}
		if s.NALFault {
			damaged[i] = true
		}
		if idrConflictIdx[s.Idx] {
			damaged[i] = true
		}
	}
	// 把 IDR 冲突传播到所在 GOP：同步帧之间的全部样本视为受影响。
	for i := range samples {
		if idrConflictIdx[samples[i].Idx] {
			markGOP(damaged, samples, i)
		}
	}
	r.Segments = mergeSegments(samples, damaged)
	for _, seg := range r.Segments {
		r.DamagedTick += seg.EndTick - seg.StartTick
	}
	r.GopMaxMillis = media.TicksToMillis(r.GopMaxTick, uint32(common.Num))
	r.DamagedMillis = media.TicksToMillis(r.DamagedTick, uint32(common.Num))
	return r
}

// markGOP 标记冲突样本所在 GOP：从前一个同步帧的下一帧开始，到下一个
// 同步帧（不含）为止；若 at 本身是同步帧，则从 at 开始。
func markGOP(damaged []bool, samples []Sample, at int) {
	start := at
	if !samples[at].IsSync {
		for start > 0 && !samples[start-1].IsSync {
			start--
		}
	}
	end := at
	for end+1 < len(samples) && !samples[end+1].IsSync {
		end++
	}
	for i := start; i <= end && i < len(samples); i++ {
		damaged[i] = true
	}
}

// mergeSegments 把连续受损样本合并为区段，并汇总错误码。
func mergeSegments(samples []Sample, damaged []bool) []Segment {
	var segs []Segment
	i := 0
	for i < len(samples) {
		if !damaged[i] {
			i++
			continue
		}
		start := i
		for i+1 < len(samples) && damaged[i+1] {
			i++
		}
		end := i
		seg := Segment{
			StartTick: samples[start].StartTick,
			EndTick:   samples[end].EndTick,
			FileStart: samples[start].FileStart,
			FileEnd:   samples[end].FileEnd,
		}
		for k := start; k <= end; k++ {
			seg.Samples = append(seg.Samples, samples[k].Idx)
		}
		segs = append(segs, seg)
		i++
	}
	return segs
}
