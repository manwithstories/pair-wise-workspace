package isobmff

import (
	"math"

	"github.com/abema/go-mp4"

	"bcastq/internal/media"
)

// TimelineSample 是重建后的单样本时间信息，单位为轨道时基刻度。
type TimelineSample struct {
	Idx int   // 0 基样本序号
	DTS int64 // 解码时间戳
	PTS int64 // 呈现时间戳（DTS + 有符号 ctts 偏移）
	CTO int32 // 合成偏移（有符号）
}

// Timeline 是整条轨道的 DTS/PTS 重建结果。
type Timeline struct {
	Samples   []TimelineSample
	Timescale uint32
	EditShift int64 // elst 引入的 media_time 平移（轨道刻度）
	HasEdit   bool
}

// BuildTimeline 依据 stts 重建 DTS、有符号 ctts 重建 PTS，并应用编辑列表。
// 任何计数不一致或加法溢出都返回结构化故障，绝不静默修正。
func (t *Track) BuildTimeline() (*Timeline, media.Faults) {
	var faults media.Faults
	if t.Stts == nil {
		return nil, media.Faults{media.NewFault(media.FaultSampleCountOOB, "missing stts box")}
	}
	if t.Timescale == 0 {
		return nil, media.Faults{media.NewFault(media.FaultTimescaleInvalid, "zero timescale")}
	}
	n := t.SampleCount
	if n == 0 {
		return nil, media.Faults{media.NewFault(media.FaultSampleCountOOB, "no samples rebuilt before timeline")}
	}
	dts := make([]int64, n)
	var cur int64
	idx := 0
	for _, e := range t.Stts.Entries {
		if e.SampleCount == 0 {
			faults = append(faults, media.NewFault(media.FaultSampleCountOOB,
				"stts entry with zero sample_count").WithSample(idx))
			return nil, faults
		}
		for k := uint32(0); k < e.SampleCount; k++ {
			if idx >= n {
				faults = append(faults, media.NewFault(media.FaultSampleCountOOB,
					"stts declares more samples (%d+) than stsz %d", idx, n).WithSample(idx))
				return nil, faults
			}
			dts[idx] = cur
			if addOverflows(cur, int64(e.SampleDelta)) {
				faults = append(faults, media.NewFault(media.FaultTimescaleInvalid,
					"DTS accumulation overflow at sample %d", idx).WithSample(idx))
				return nil, faults
			}
			cur += int64(e.SampleDelta)
			idx++
		}
	}
	if idx != n {
		faults = append(faults, media.NewFault(media.FaultSampleCountOOB,
			"stts covers %d samples but stsz declares %d", idx, n))
		return nil, faults
	}
	ctos, f := expandCtts(t.Ctts, n)
	if f != nil {
		return nil, media.Faults{f}
	}
	samples := make([]TimelineSample, n)
	for i := 0; i < n; i++ {
		pts, ok := addSigned(dts[i], int64(ctos[i]))
		if !ok {
			faults = append(faults, media.NewFault(media.FaultTimescaleInvalid,
				"PTS overflow at sample %d", i).WithSample(i))
			return nil, faults
		}
		samples[i] = TimelineSample{Idx: i, DTS: dts[i], PTS: pts, CTO: ctos[i]}
	}
	tl := &Timeline{Samples: samples, Timescale: t.Timescale}
	if shift, has, f := t.editShift(); f != nil {
		return nil, media.Faults{f}
	} else if has {
		tl.HasEdit = true
		tl.EditShift = shift
		for i := range tl.Samples {
			s, ok := addSigned(tl.Samples[i].PTS, -shift)
			if !ok {
				faults = append(faults, media.NewFault(media.FaultTimescaleInvalid,
					"edit shift overflow at sample %d", i).WithSample(i))
				return nil, faults
			}
			tl.Samples[i].PTS = s
		}
	}
	return tl, faults
}

// expandCtts 把运行长度 ctts 展开为逐样本有符号偏移；无 ctts 时全零。
func expandCtts(ctts *mp4.Ctts, n int) ([]int32, *media.Fault) {
	out := make([]int32, n)
	if ctts == nil {
		return out, nil
	}
	idx := 0
	for _, e := range ctts.Entries {
		var off int32
		if ctts.Version == 1 {
			off = e.SampleOffsetV1
		} else {
			off = int32(e.SampleOffsetV0)
		}
		for k := uint32(0); k < e.SampleCount; k++ {
			if idx >= n {
				return nil, media.NewFault(media.FaultSampleCountOOB,
					"ctts declares more than %d samples", n).WithSample(idx)
			}
			out[idx] = off
			idx++
		}
	}
	if idx != n {
		return nil, media.NewFault(media.FaultSampleCountOOB,
			"ctts covers %d samples but %d expected", idx, n)
	}
	return out, nil
}

// editShift 取首个非空编辑的 media_time 作为整体平移；media_time=-1
// 表示空编辑（延迟启动），跳过。
func (t *Track) editShift() (int64, bool, *media.Fault) {
	if t.Elst == nil || len(t.Elst.Entries) == 0 {
		return 0, false, nil
	}
	for _, e := range t.Elst.Entries {
		var mt int64
		if t.Elst.Version == 1 {
			mt = e.MediaTimeV1
		} else {
			mt = int64(e.MediaTimeV0)
		}
		if mt == -1 {
			continue // 空编辑
		}
		if mt < 0 {
			return 0, false, media.NewFault(media.FaultTimescaleInvalid,
				"negative edit media_time %d", mt)
		}
		return mt, true, nil
	}
	return 0, false, nil
}

// ToCommon 把轨道刻度时间换算到公共整数时基，溢出显式报错。
func (tl *Timeline) ToCommon(ticks int64, common media.Rat) (int64, error) {
	return media.ScaleTicks(ticks, media.Rat{Num: uint64(tl.Timescale), Den: 1}, common)
}

func addOverflows(a, b int64) bool {
	if b > 0 && a > math.MaxInt64-b {
		return true
	}
	if b < 0 && a < math.MinInt64-b {
		return true
	}
	return false
}

func addSigned(a, b int64) (int64, bool) {
	if addOverflows(a, b) {
		return 0, false
	}
	return a + b, true
}
