package media

import (
	"errors"
	"math"
	"testing"
)

func TestGCDLCM(t *testing.T) {
	if g := GCD(48, 18); g != 6 {
		t.Fatalf("GCD(48,18)=%d, want 6", g)
	}
	l, err := LCM(4, 6)
	if err != nil || l != 12 {
		t.Fatalf("LCM(4,6)=%d,%v want 12", l, err)
	}
	// MaxUint64/2 与 3 的 LCM = MaxUint64/2*3，必然溢出。
	if _, err := LCM(math.MaxUint64/2, 3); !errors.Is(err, ErrOverflow) {
		t.Fatalf("LCM overflow not detected: %v", err)
	}
}

func TestScaleTicks(t *testing.T) {
	// 90k 时基下 3003 个刻度 -> 24k 时基（29.97fps 场景）。
	got, err := ScaleTicks(3003, Rat{Num: 90000, Den: 1}, Rat{Num: 24000, Den: 1})
	if err != nil {
		t.Fatal(err)
	}
	// 3003*24000/90000 = 800.8 -> 四舍五入 801
	if got != 801 {
		t.Fatalf("scale=%d want 801", got)
	}
	// 秒 -> 毫秒。
	ms, err := ScaleTicks(2, Rat{Num: 1, Den: 1}, Rat{Num: 1000, Den: 1})
	if err != nil || ms != 2000 {
		t.Fatalf("ms=%d err=%v want 2000", ms, err)
	}
	// 负值（有符号 ctts 场景）。
	neg, err := ScaleTicks(-900, Rat{Num: 90000, Den: 1}, Rat{Num: 1000, Den: 1})
	if err != nil || neg != -10 {
		t.Fatalf("neg=%d err=%v want -10", neg, err)
	}
	// 溢出检测。
	_, err = ScaleTicks(math.MaxInt64, Rat{Num: 1, Den: 1}, Rat{Num: 1 << 40, Den: 1})
	if !errors.Is(err, ErrOverflow) {
		t.Fatalf("overflow not detected: %v", err)
	}
}

func TestCommonTimebase(t *testing.T) {
	tb, err := CommonTimebase([]uint32{24000, 30000, 90000}, 1<<20)
	if err != nil || tb.Num != 360000 {
		t.Fatalf("tb=%+v err=%v want 360000", tb, err)
	}
	// 超过上限时退化为最大时基而非报错。
	tb2, err := CommonTimebase([]uint32{90000, 100000}, 1000)
	if err != nil || tb2.Num != 100000 {
		t.Fatalf("fallback tb=%+v err=%v want 100000", tb2, err)
	}
	if _, err := CommonTimebase(nil, 1000); err == nil {
		t.Fatal("empty timescales must error")
	}
}

func TestNormalize(t *testing.T) {
	if got := (Rat{Num: 90000, Den: 24000}).Normalize(); got != (Rat{Num: 15, Den: 4}) {
		t.Fatalf("normalize=%+v", got)
	}
}
