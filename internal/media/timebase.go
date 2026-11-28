// Package media 提供跨解析、分析、恢复与清单核验共用的统一时基与错误模型。
package media

import (
	"errors"
	"math"
)

// ErrOverflow 在有理数换算发生整数溢出时返回，调用方必须显式处理而不是截断。
var ErrOverflow = errors.New("media: rational conversion overflow")

// Rat 是一个精确的有理数时基，Num/Den 均为正数。所有时间换算都基于整数
// 有理数完成，避免浮点误差在多档表示层汇合时累积。
type Rat struct {
	Num uint64
	Den uint64
}

// GCD 返回两个无符号整数的最大公约数（欧几里得算法）。
func GCD(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// LCM 返回最小公倍数；结果超过 uint64 时返回 ErrOverflow 而不是回绕。
func LCM(a, b uint64) (uint64, error) {
	if a == 0 || b == 0 {
		return 0, nil
	}
	g := GCD(a, b)
	a1 := a / g
	if b > math.MaxUint64/a1 {
		return 0, ErrOverflow
	}
	return a1 * b, nil
}

// Normalize 约分并保证分母为正。
func (r Rat) Normalize() Rat {
	if r.Num == 0 || r.Den == 0 {
		return Rat{Num: 0, Den: 1}
	}
	g := GCD(r.Num, r.Den)
	return Rat{Num: r.Num / g, Den: r.Den / g}
}

// mulOverflow 返回 a*b 以及是否发生溢出。
func mulOverflow(a, b uint64) (uint64, bool) {
	if a != 0 && b > math.MaxUint64/a {
		return 0, true
	}
	return a * b, false
}

// ScaleTicks 将 value 个 src 时基刻度换算为 dst 时基刻度（四舍五入）。
// 换算公式：value * dst.Num * src.Den / (src.Num * dst.Den)。
// 中间量溢出时返回 ErrOverflow，保证结果可复现。
func ScaleTicks(value int64, src, dst Rat) (int64, error) {
	if src.Num == 0 || src.Den == 0 || dst.Num == 0 || dst.Den == 0 {
		return 0, errors.New("media: zero denominator in timebase")
	}
	neg := value < 0
	v := uint64(value)
	if neg {
		// 安全取绝对值（MinInt64 的绝对值也能在 uint64 中表示）。
		v = uint64(-(value + 1)) + 1
	}
	num, ok := mulOverflow(v, dst.Num)
	if ok {
		return 0, ErrOverflow
	}
	num, ok = mulOverflow(num, src.Den)
	if ok {
		return 0, ErrOverflow
	}
	den, ok := mulOverflow(src.Num, dst.Den)
	if ok {
		return 0, ErrOverflow
	}
	q := num / den
	rem := num % den
	if rem*2 >= den { // 四舍五入
		q++
	}
	if q > math.MaxInt64 {
		return 0, ErrOverflow
	}
	if neg {
		return -int64(q), nil
	}
	return int64(q), nil
}

// CommonTimebase 在多个轨道时基（单位：ticks/秒）中选取一个能整除所有
// 时基的公共整数时基；受 maxTicks 限制，无法精确整除时退化为最大时基，
// 调用方通过每路 ScaleTicks 的四舍五入获得受控误差。
func CommonTimebase(timescales []uint32, maxTicks uint64) (Rat, error) {
	if len(timescales) == 0 {
		return Rat{}, errors.New("media: no timescale supplied")
	}
	lcm := uint64(1)
	var max uint64
	for _, ts := range timescales {
		if ts == 0 {
			return Rat{}, errors.New("media: zero timescale")
		}
		if uint64(ts) > max {
			max = uint64(ts)
		}
	}
	for _, ts := range timescales {
		next, err := LCM(lcm, uint64(ts))
		if err != nil || next > maxTicks {
			// 精确公共时基不可表示：退化为最大输入时基。
			return Rat{Num: max, Den: 1}, nil
		}
		lcm = next
	}
	return Rat{Num: lcm, Den: 1}, nil
}

// TicksToMillis 把指定时基下的刻度换算为毫秒（浮点仅用于报告展示）。
func TicksToMillis(ticks int64, timescale uint32) float64 {
	if timescale == 0 {
		return 0
	}
	return float64(ticks) * 1000.0 / float64(timescale)
}
