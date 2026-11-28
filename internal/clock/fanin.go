// Package clock 在整数公共时基上汇合多档表示层，校验收尾边界与同步帧位置。
package clock

import (
	"fmt"

	"bcastq/internal/media"
)

// Boundary 是一档表示层参与汇合的边界信息（时间均为公共时基刻度）。
type Boundary struct {
	Name      string
	FirstPTS  int64
	LastPTS   int64
	SyncTicks []int64 // 该档全部同步帧的公共时基位置
}

// Verdict 是一次边界汇合的裁决。
type Verdict struct {
	Common          media.Rat
	DriftTick       int64 // 跨档最大漂移（首尾边界与同步帧位置的最大极差）
	DriftMillis     float64
	Blocked         bool
	Participating   []string // 参与超限漂移的档位
	HeadDriftTick   int64
	TailDriftTick   int64
	SyncDriftTick   int64
}

// absTick 返回整数绝对值。
func absTick(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// spread 返回一组刻度的极差（max-min）。
func spread(vals []int64) int64 {
	if len(vals) == 0 {
		return 0
	}
	mn, mx := vals[0], vals[0]
	for _, v := range vals[1:] {
		if v < mn {
			mn = v
		}
		if v > mx {
			mx = v
		}
	}
	return mx - mn
}

// FanIn 在公共整数时基上比较各档首尾 PTS 与同步帧位置。任一维度漂移
// 超过 maxDriftTick 即阻止该边界封装，并指出参与的档位。
func FanIn(bounds []Boundary, common media.Rat, maxDriftTick int64) (*Verdict, media.Faults) {
	v := &Verdict{Common: common}
	if len(bounds) == 0 {
		return nil, media.Faults{media.NewFault(media.FaultArgument, "no boundaries to fan in")}
	}
	heads := make([]int64, len(bounds))
	tails := make([]int64, len(bounds))
	for i, b := range bounds {
		heads[i] = b.FirstPTS
		tails[i] = b.LastPTS
	}
	v.HeadDriftTick = spread(heads)
	v.TailDriftTick = spread(tails)
	v.SyncDriftTick = syncSpread(bounds)
	v.DriftTick = maxTick(v.HeadDriftTick, v.TailDriftTick, v.SyncDriftTick)
	v.DriftMillis = media.TicksToMillis(v.DriftTick, uint32(common.Num))
	if v.DriftTick > maxDriftTick {
		v.Blocked = true
		v.Participating = driftingReps(bounds, maxDriftTick,
			v.HeadDriftTick, v.TailDriftTick, v.SyncDriftTick)
		return v, media.Faults{driftFault(v)}
	}
	return v, nil
}

// syncSpread 比较各档“首个同步帧”位置的极差；档位无同步帧时跳过。
func syncSpread(bounds []Boundary) int64 {
	var firstSync []int64
	for _, b := range bounds {
		if len(b.SyncTicks) > 0 {
			firstSync = append(firstSync, b.SyncTicks[0])
		}
	}
	return spread(firstSync)
}

// driftingReps 找出在任一超限维度上偏离档位中位值的参与者。
func driftingReps(bounds []Boundary, maxDrift, headD, tailD, syncD int64) []string {
	var names []string
	headMed := median(heads(bounds))
	tailMed := median(tails(bounds))
	syncMed := median(firstSyncs(bounds))
	for _, b := range bounds {
		hit := false
		if headD > maxDrift && absTick(b.FirstPTS-headMed) > maxDrift {
			hit = true
		}
		if tailD > maxDrift && absTick(b.LastPTS-tailMed) > maxDrift {
			hit = true
		}
		if syncD > maxDrift && len(b.SyncTicks) > 0 &&
			absTick(b.SyncTicks[0]-syncMed) > maxDrift {
			hit = true
		}
		if hit {
			names = append(names, b.Name)
		}
	}
	if len(names) == 0 { // 极端情况下兜底：全部列为参与者
		for _, b := range bounds {
			names = append(names, b.Name)
		}
	}
	return names
}

func driftFault(v *Verdict) *media.Fault {
	return media.NewFault(media.FaultClockDrift,
		"clock drift %d ticks (%.3f ms) exceeds limit; reps=%s",
		v.DriftTick, v.DriftMillis, fmt.Sprint(v.Participating)).
		WithInterval(0, v.DriftTick)
}

func maxTick(a, b, c int64) int64 {
	m := a
	if b > m {
		m = b
	}
	if c > m {
		m = c
	}
	return m
}

func heads(b []Boundary) []int64 { out := make([]int64, len(b)); for i, x := range b { out[i] = x.FirstPTS }; return out }
func tails(b []Boundary) []int64 { out := make([]int64, len(b)); for i, x := range b { out[i] = x.LastPTS }; return out }
func firstSyncs(b []Boundary) []int64 {
	var out []int64
	for _, x := range b {
		if len(x.SyncTicks) > 0 {
			out = append(out, x.SyncTicks[0])
		}
	}
	return out
}

func int64s(in []int64) []int64 { return in }

// median 返回排序后的中位值（拷贝输入，不改原切片）。
func median(in []int64) int64 {
	if len(in) == 0 {
		return 0
	}
	cp := append([]int64(nil), in...)
	// 简单插入排序，档位数量很小。
	for i := 1; i < len(cp); i++ {
		for j := i; j > 0 && cp[j-1] > cp[j]; j-- {
			cp[j-1], cp[j] = cp[j], cp[j-1]
		}
	}
	return cp[len(cp)/2]
}
