// Package clock 提供统一的有理数时基及制式换算。
//
// 所有子系统（解析、合轨、执行、渲染）共用同一时基，避免逐轨
// 浮点换算积累偏移。时间以有理数秒表示，支持负时间。
package clock

import (
	"fmt"
	"strconv"
)

// Rational 表示精确的有理数时间（秒），分母恒正、已约分。
type Rational struct {
	Num int64
	Den int64
}

func gcd(a, b int64) int64 {
	if a < 0 {
		a = -a
	}
	if b < 0 {
		b = -b
	}
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// New 构造并规范化有理数；den 为 0 时 panic（属编程错误）。
func New(num, den int64) Rational {
	if den == 0 {
		panic("clock: zero denominator")
	}
	if den < 0 {
		num, den = -num, -den
	}
	if num == 0 {
		return Rational{0, 1}
	}
	g := gcd(num, den)
	return Rational{num / g, den / g}
}

// Float64 返回近似浮点秒值，仅用于展示与统计，不参与换算。
func (r Rational) Float64() float64 { return float64(r.Num) / float64(r.Den) }

// Millis 返回近似毫秒值。
func (r Rational) Millis() float64 { return r.Float64() * 1000 }

func (r Rational) Add(o Rational) Rational { return New(r.Num*o.Den+o.Num*r.Den, r.Den*o.Den) }
func (r Rational) Sub(o Rational) Rational { return New(r.Num*o.Den-o.Num*r.Den, r.Den*o.Den) }
func (r Rational) Mul(o Rational) Rational { return New(r.Num*o.Num, r.Den*o.Den) }
func (r Rational) Neg() Rational           { return Rational{-r.Num, r.Den} }

// Cmp 比较两个有理数：-1/0/1。
func (r Rational) Cmp(o Rational) int {
	l, rr := r.Num*o.Den, o.Num*r.Den
	switch {
	case l < rr:
		return -1
	case l > rr:
		return 1
	}
	return 0
}

func (r Rational) String() string {
	if r.Den == 1 {
		return strconv.FormatInt(r.Num, 10)
	}
	return strconv.FormatInt(r.Num, 10) + "/" + strconv.FormatInt(r.Den, 10)
}

// FrameRate 以有理数 fps 描述制式，如 30000/1001（29.97）。
type FrameRate struct {
	Num int64 // 帧率分子
	Den int64 // 帧率分母
}

// 常用制式。
var (
	FPS24   = FrameRate{24, 1}
	FPS25   = FrameRate{25, 1}
	FPS30   = FrameRate{30, 1}
	FPS2997 = FrameRate{30000, 1001}
)

// Valid 报告制式是否合法。
func (fr FrameRate) Valid() bool { return fr.Num > 0 && fr.Den > 0 }

// FrameDuration 返回单帧时长（秒）。
func (fr FrameRate) FrameDuration() Rational { return New(fr.Den, fr.Num) }

// FrameToTime 将帧号换算为时间轴上的精确时刻，帧号可为负。
func (fr FrameRate) FrameToTime(frame int64) Rational { return New(frame*fr.Den, fr.Num) }

// TimeToFrame 将时刻换算为最近帧号（四舍五入，支持负时刻）。
func (fr FrameRate) TimeToFrame(t Rational) int64 {
	return divRound(t.Num*fr.Num, t.Den*fr.Den)
}

// divRound 计算 num/den 并四舍五入到最近整数（远离零方向）。
func divRound(num, den int64) int64 {
	if den < 0 {
		num, den = -num, -den
	}
	q := num / den
	r := num % den
	if r < 0 {
		r = -r
	}
	if 2*r >= den {
		if num >= 0 {
			q++
		} else {
			q--
		}
	}
	return q
}

// DropFrame 报告该制式是否使用丢帧时间码（仅 30000/1001）。
func (fr FrameRate) DropFrame() bool { return fr.Num == 30000 && fr.Den == 1001 }

// nominalFPS 返回时间码显示用的标称帧率。
func (fr FrameRate) nominalFPS() int64 {
	if fr.DropFrame() {
		return 30
	}
	return divRound(fr.Num, fr.Den)
}

// FormatTimecode 将帧号格式化为 HH:MM:SS:FF；丢帧制式帧号前用 ';'。
// 负帧号加 '-' 前缀，便于复核历史素材的负时间区段。
func (fr FrameRate) FormatTimecode(frame int64) string {
	neg := frame < 0
	if neg {
		frame = -frame
	}
	nominal := fr.nominalFPS()
	sep := ":"
	if fr.DropFrame() {
		sep = ";"
		frame = dropToNominal(frame)
	}
	f := frame % nominal
	s := frame / nominal % 60
	m := frame / (nominal * 60) % 60
	h := frame / (nominal * 3600)
	if neg {
		return fmt.Sprintf("-%02d:%02d:%02d%s%02d", h, m, s, sep, f)
	}
	return fmt.Sprintf("%02d:%02d:%02d%s%02d", h, m, s, sep, f)
}

// dropToNominal 把丢帧制式的实际帧号映射为标称 30fps 的显示帧号。
// 每分钟（除每第 10 分钟）丢弃帧号 0、1：每 10 分钟实际 17982 帧。
func dropToNominal(frame int64) int64 {
	const (
		perMinute = 1798  // 1800 - 2
		per10Min  = 17982 // 1800 + 1798*9
	)
	d := frame / per10Min
	m := frame % per10Min
	var extra int64
	if m >= 2 {
		extra = 2 * ((m - 2) / perMinute)
	}
	return frame + 18*d + extra
}
