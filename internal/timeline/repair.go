package timeline

import (
	"math/bits"
	"sort"
)

// Packet 是边缘节点接收到的原始媒体包，顺序可能被打乱或重复。
type Packet struct {
	Seq    int    // 源端单调序号
	PTS    int64  // 接收侧原始 PTS（可能回绕/倒退），单位为统一时间基准 ticks
	Size   int    // 载荷大小（样例采样块）
	Dup    bool   // 标记为重复投递的副本
	Cross  bool   // 采样块跨越剪辑点
	Source string // 来源标识，用于哈希与核验
}

// RepairedPacket 是修复后的媒体包，PTS 位于统一单调时间轴上。
type RepairedPacket struct {
	Packet
	FixedPTS  int64 // 修复后的单调 PTS
	Wrapped   bool  // 本包发生过时钟回绕
	Reordered bool  // 本包曾处于乱序位置
}

// RepairStats 汇总单轨修复结果。
type RepairStats struct {
	Input      int
	Duplicates int
	Wrapped    int
	Reordered  int
	Output     int
}

// Add64 计算 a+b；第二个返回值为 false 表示发生有符号整数溢出。
func Add64(a, b int64) (int64, bool) {
	sum := a + b
	// 仅同号相加可能溢出，且溢出后符号位翻转。
	overflow := (a^b) >= 0 && (a^sum) < 0
	return sum, !overflow
}

// RepairPackets 以统一媒体时间基准修复乱序、重复与回绕时间戳。
// tolerance 为允许的无回绕倒退幅度（ticks）；超出容差的倒退返回可定位错误。
func RepairPackets(trackID string, packets []Packet, tolerance int64) ([]RepairedPacket, RepairStats, error) {
	stats := RepairStats{Input: len(packets)}
	ordered := make([]Packet, len(packets))
	copy(ordered, packets)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Seq != ordered[j].Seq {
			return ordered[i].Seq < ordered[j].Seq
		}
		return ordered[i].PTS < ordered[j].PTS
	})

	// 在原始输入上标记乱序包：其前面出现过序号更大的包（构成逆序对）。
	outOfOrder := make(map[int]bool)
	runningMax := 0
	for i, p := range packets {
		if i > 0 && p.Seq < runningMax {
			outOfOrder[p.Seq] = true
		}
		if p.Seq > runningMax {
			runningMax = p.Seq
		}
	}

	seenSeq := make(map[int]bool, len(ordered))
	out := make([]RepairedPacket, 0, len(ordered))
	var wrapCount int64 // 已累计的回绕周期数
	var prevFixed int64
	havePrev := false

	for idx := range ordered {
		p := ordered[idx]
		reordered := outOfOrder[p.Seq]
		// 重复：同序号重复投递（含显式 Dup 标记）。
		if seenSeq[p.Seq] || p.Dup {
			stats.Duplicates++
			continue
		}
		seenSeq[p.Seq] = true
		if reordered {
			stats.Reordered++
		}

		fixed := p.PTS
		wrapped := false
		if havePrev {
			delta := prevFixed - fixed // 未修正时的倒退量
			switch {
			case delta < 0:
				// 正常前进（或已由回绕周期修正）。
			case delta <= tolerance:
				// 容差内的抖动：钳制到上一个时间戳，保持单调。
				fixed = prevFixed
			default:
				// 超出容差：回绕时钟按周期抬升，否则判定为异常倒退。
				if fixed < WrapMod/2 && prevFixed > WrapMod/2 {
					next, ok := applyWrap(fixed, wrapCount+1)
					if !ok {
						return nil, stats, NewInputError(trackID, "", "回绕周期计数溢出 @seq=%d", p.Seq)
					}
					wrapCount++
					fixed, wrapped = next, true
					stats.Wrapped++
				}
				if !wrapped || fixed < prevFixed {
					return nil, stats, NewInputError(trackID, "",
						"时间戳倒退超出容差 @seq=%d pts=%d prev=%d tolerance=%d",
						p.Seq, p.PTS, prevFixed, tolerance)
				}
			}
		}
		out = append(out, RepairedPacket{
			Packet:    p,
			FixedPTS:  fixed,
			Wrapped:   wrapped,
			Reordered: reordered,
		})
		prevFixed = fixed
		havePrev = true
	}
	stats.Output = len(out)
	return out, stats, nil
}

// applyWrap 把回绕后的低 33 位 PTS 抬升到第 wrapCount 个周期。
// 回绕基数（wrapCount*2^33）本就可能超过 2^32，Mul64 的高位是合法部分；
// 仅当最终加法进位（超过 2^64）时判定溢出。
func applyWrap(pts, wrapCount int64) (int64, bool) {
	if wrapCount <= 0 || pts < 0 {
		return 0, false
	}
	hi, lo := bits.Mul64(uint64(wrapCount), uint64(WrapMod))
	sum, carry := bits.Add64(lo, uint64(pts), 0)
	if carry != 0 {
		hi++
	}
	if hi != 0 {
		return 0, false // 结果超过 2^64
	}
	return int64(sum), true
}
