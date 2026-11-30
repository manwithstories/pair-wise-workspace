package clock

import "testing"

func TestRationalNormalize(t *testing.T) {
	r := New(4, -6)
	if r.Num != -2 || r.Den != 3 {
		t.Fatalf("normalize: got %v", r)
	}
	if New(0, 7) != (Rational{0, 1}) {
		t.Fatal("zero should normalize to 0/1")
	}
}

func TestRationalArithmetic(t *testing.T) {
	a := New(1, 3)
	b := New(1, 6)
	if got := a.Add(b); got != (Rational{1, 2}) {
		t.Fatalf("add: %v", got)
	}
	if got := a.Sub(b); got != (Rational{1, 6}) {
		t.Fatalf("sub: %v", got)
	}
	if got := a.Mul(b); got != (Rational{1, 18}) {
		t.Fatalf("mul: %v", got)
	}
	if New(-1, 2).Cmp(New(1, 2)) != -1 || New(1, 2).Cmp(New(2, 4)) != 0 {
		t.Fatal("cmp")
	}
}

func TestFrameToTimeExact(t *testing.T) {
	// 30000/1001：第 30000 帧应精确等于 1001 秒，无浮点积累。
	got := FPS2997.FrameToTime(30000)
	if got != (Rational{1001, 1}) {
		t.Fatalf("got %v", got)
	}
	// 负帧号。
	neg := FPS24.FrameToTime(-48)
	if neg != (Rational{-2, 1}) {
		t.Fatalf("neg: %v", neg)
	}
}

func TestTimeToFrameRoundTrip(t *testing.T) {
	for _, fr := range []FrameRate{FPS24, FPS25, FPS30, FPS2997} {
		for _, f := range []int64{-100, -1, 0, 1, 42, 107892} {
			if got := fr.TimeToFrame(fr.FrameToTime(f)); got != f {
				t.Fatalf("%v frame %d round trip: %d", fr, f, got)
			}
		}
	}
}

func TestTimecodeNonDrop(t *testing.T) {
	if got := FPS25.FormatTimecode(25*3600 + 25*60 + 25 + 7); got != "01:01:01:07" {
		t.Fatalf("got %s", got)
	}
	if got := FPS24.FormatTimecode(-48); got != "-00:00:02:00" {
		t.Fatalf("neg: got %s", got)
	}
}

func TestTimecodeDropFrame(t *testing.T) {
	cases := map[int64]string{
		0:     "00:00:00;00",
		1799:  "00:00:59;29",
		1800:  "00:01:00;02", // 分钟边界丢弃 ;00 ;01
		17982: "00:10:00;00", // 每第 10 分钟不丢
		19782: "00:11:00;02",
	}
	for frame, want := range cases {
		if got := FPS2997.FormatTimecode(frame); got != want {
			t.Fatalf("frame %d: got %s want %s", frame, got, want)
		}
	}
}
