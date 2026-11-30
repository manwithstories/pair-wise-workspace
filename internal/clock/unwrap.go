package clock

// Unwrapper 展开模 M 的回绕时间戳，并标记异常跳变。
// 异常跳变只标记不可信，绝不静默改写时间值。
type Unwrapper struct {
	Modulus int64 // 回绕模数，如 1<<33；<=0 表示无回绕
	MaxJump int64 // 展开后相邻步长绝对值上限，超过视为异常；<=0 不检查

	prevRaw int64
	cur     int64
	started bool
}

// Unwrap 输入一个原始采样值，返回展开后的连续值。
// ok=false 表示该点相对前一点的步长异常（不可信区间），
// 返回值仍按回绕规则展开，由调用方决定如何处理。
func (u *Unwrapper) Unwrap(v int64) (int64, bool) {
	if !u.started {
		u.started = true
		u.prevRaw = v
		u.cur = v
		return v, true
	}
	d := v - u.prevRaw
	if u.Modulus > 0 {
		half := u.Modulus / 2
		for d <= -half {
			d += u.Modulus
		}
		for d > half {
			d -= u.Modulus
		}
	}
	u.prevRaw = v
	u.cur += d
	ok := u.MaxJump <= 0 || (d <= u.MaxJump && d >= -u.MaxJump)
	return u.cur, ok
}

// DriftCorrector 基于可信样本对（参考时刻, 受损读数）做最小二乘
// 拟合，估计线性漂移（斜率+截距）并校正渐进漂移。
type DriftCorrector struct {
	n              int64
	sx, sy         float64
	sxx, sxy       float64
}

// Add 加入一对可信样本：expected 为参考时刻（秒），
// actual 为同一时刻受损时钟的读数（秒）。
func (d *DriftCorrector) Add(expected, actual float64) {
	dev := actual - expected // 拟合偏差，数值更稳定
	d.n++
	d.sx += expected
	d.sy += dev
	d.sxx += expected * expected
	d.sxy += expected * dev
}

// Params 返回漂移斜率（秒/秒）与截距（秒）；样本不足时 ok=false。
func (d *DriftCorrector) Params() (slope, intercept float64, ok bool) {
	if d.n < 2 {
		return 0, 0, false
	}
	den := float64(d.n)*d.sxx - d.sx*d.sx
	if den == 0 {
		return 0, 0, false
	}
	slope = (float64(d.n)*d.sxy - d.sx*d.sy) / den
	intercept = (d.sy - slope*d.sx) / float64(d.n)
	return slope, intercept, true
}

// Correct 去除漂移，返回校正后的时刻及相对参考时刻的残差。
// 样本不足时原样返回 actual，残差为 0。
func (d *DriftCorrector) Correct(expected, actual float64) (corrected, residual float64) {
	slope, intercept, ok := d.Params()
	if !ok {
		return actual, 0
	}
	corrected = actual - (slope*expected + intercept)
	return corrected, corrected - expected
}
