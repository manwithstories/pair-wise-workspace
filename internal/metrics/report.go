// Package metrics 统计同步误差、恢复率与延迟，输出终端数值报表。
package metrics

import (
	"fmt"
	"sort"
	"strings"
)

// Report 汇总一次恢复执行的可复核指标。
type Report struct {
	Frames               int64
	SyncErrorMs          float64 // 帧时间戳相对参考时基的最大绝对误差
	PacketRecoveryRate   float64 // 已恢复损坏 / 注入损坏
	P95LatencyMs         float64
	CorruptionsTotal     int
	CorruptionsRecovered int
	Failures             int
	IndexRebuilt         bool
	ResumeHashEqual      bool
}

// Percentile 计算样本的 p 百分位（0-100），空样本返回 0。
func Percentile(samples []float64, p float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	s := append([]float64(nil), samples...)
	sort.Float64s(s)
	rank := p / 100 * float64(len(s)-1)
	lo := int(rank)
	hi := lo + 1
	if hi >= len(s) {
		return s[lo]
	}
	frac := rank - float64(lo)
	return s[lo]*(1-frac) + s[hi]*frac
}

// MaxAbs 返回样本最大绝对值。
func MaxAbs(samples []float64) float64 {
	m := 0.0
	for _, v := range samples {
		if v < 0 {
			v = -v
		}
		if v > m {
			m = v
		}
	}
	return m
}

// Lines 输出 key=value 行，供终端核验。
func (r Report) Lines() []string {
	return []string{
		fmt.Sprintf("frames=%d", r.Frames),
		fmt.Sprintf("sync_error_ms=%.3f", r.SyncErrorMs),
		fmt.Sprintf("packet_recovery_rate=%.4f", r.PacketRecoveryRate),
		fmt.Sprintf("p95_latency_ms=%.3f", r.P95LatencyMs),
		fmt.Sprintf("corruptions_total=%d", r.CorruptionsTotal),
		fmt.Sprintf("corruptions_recovered=%d", r.CorruptionsRecovered),
		fmt.Sprintf("failures=%d", r.Failures),
		fmt.Sprintf("index_rebuilt=%t", r.IndexRebuilt),
		fmt.Sprintf("resume_hash_equal=%t", r.ResumeHashEqual),
	}
}

func (r Report) String() string {
	return strings.Join(r.Lines(), "\n")
}
