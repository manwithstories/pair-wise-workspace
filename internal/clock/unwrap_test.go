package clock

import (
	"math"
	"testing"
)

func TestUnwrapNoWrap(t *testing.T) {
	u := &Unwrapper{Modulus: 1 << 16}
	for i, v := range []int64{100, 200, 300, 400} {
		got, ok := u.Unwrap(v)
		if !ok || got != v {
			t.Fatalf("i=%d got %d ok=%v", i, got, ok)
		}
	}
}

func TestUnwrapAcrossWrap(t *testing.T) {
	u := &Unwrapper{Modulus: 1 << 16}
	raw := []int64{65530, 65535, 2, 9, 65534} // 正向回绕后再反向回绕
	want := []int64{65530, 65535, 65538, 65545, 65534}
	for i, v := range raw {
		got, ok := u.Unwrap(v)
		if !ok || got != want[i] {
			t.Fatalf("i=%d got %d ok=%v want %d", i, got, ok, want[i])
		}
	}
}

func TestUnwrapAbnormalJumpFlagged(t *testing.T) {
	u := &Unwrapper{Modulus: 1 << 16, MaxJump: 100}
	u.Unwrap(1000)
	u.Unwrap(1050) // 正常
	got, ok := u.Unwrap(3000)
	if ok {
		t.Fatal("异常跳变应标记不可信")
	}
	if got != 3000 {
		t.Fatalf("值不得被改写, got %d", got)
	}
	// 后续以新基准继续展开。
	if got, ok = u.Unwrap(3050); !ok || got != 3050 {
		t.Fatalf("恢复后续展开: got %d ok=%v", got, ok)
	}
}

func TestDriftCorrect(t *testing.T) {
	var d DriftCorrector
	const slope = 50e-6 // 50ppm
	const intercept = 0.002
	for i := 0; i < 200; i++ {
		exp := float64(i) * 0.04
		act := exp + slope*exp + intercept
		d.Add(exp, act)
	}
	s, c, ok := d.Params()
	if !ok {
		t.Fatal("params")
	}
	if math.Abs(s-slope) > 1e-9 || math.Abs(c-intercept) > 1e-9 {
		t.Fatalf("slope=%v intercept=%v", s, c)
	}
	exp := 100.0
	act := exp + slope*exp + intercept
	corr, res := d.Correct(exp, act)
	if math.Abs(corr-exp) > 1e-6 || math.Abs(res) > 1e-6 {
		t.Fatalf("corrected=%v residual=%v", corr, res)
	}
}

func TestDriftInsufficientSamples(t *testing.T) {
	var d DriftCorrector
	d.Add(1, 1.5)
	corr, res := d.Correct(2, 2.5)
	if corr != 2.5 || res != 0 {
		t.Fatalf("样本不足应原样返回: %v %v", corr, res)
	}
}
