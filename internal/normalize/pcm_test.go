package normalize

import (
	"testing"

	"github.com/clearliu/archivectl/internal/fault"
)

func cfg48() Config {
	return Config{
		SourceRate: 48000, SourceBits: 24, SourceChan: 4,
		TargetRate: 48000, TargetBits: 24, TargetChan: 4,
		ChannelMap: []int{0, 1, 2, 3},
	}
}

func ramp(frames, ch int) []int32 {
	out := make([]int32, frames*ch)
	for i := 0; i < frames; i++ {
		for c := 0; c < ch; c++ {
			out[i*ch+c] = int32(i*10 + c)
		}
	}
	return out
}

func TestNormalizeIdentityAtTargetRate(t *testing.T) {
	src := ramp(100, 4)
	res, err := Normalize(src, cfg48())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Frames) != 100 {
		t.Fatalf("frames=%d want 100", len(res.Frames))
	}
	for i := 0; i < 100; i++ {
		for c := 0; c < 4; c++ {
			if res.Frames[i].Samples[c] != src[i*4+c] {
				t.Fatalf("frame %d ch %d = %d want %d", i, c, res.Frames[i].Samples[c], src[i*4+c])
			}
		}
	}
}

func TestNormalizeAppliesChannelMap(t *testing.T) {
	src := ramp(4, 4)
	cfg := cfg48()
	cfg.ChannelMap = []int{2, 3, 0, 1}
	res, err := Normalize(src, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// source channel 0 (value i*10+0) must land on target channel 2.
	if res.Frames[3].Samples[2] != src[3*4+0] || res.Frames[3].Samples[0] != src[3*4+2] {
		t.Fatalf("channel map not applied: %v", res.Frames[3].Samples)
	}
}

func TestNormalizeResamples44100To48000(t *testing.T) {
	src := make([]int32, 44100*4) // 1 second of silence-ish DC
	for i := range src {
		src[i] = 100
	}
	cfg := cfg48()
	cfg.SourceRate = 44100
	res, err := Normalize(src, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Frames) != 48000 {
		t.Fatalf("frames=%d want 48000", len(res.Frames))
	}
	if res.Frames[0].SourceIndex != 0 {
		t.Fatalf("first source index=%d", res.Frames[0].SourceIndex)
	}
	if last := res.Frames[len(res.Frames)-1].SourceIndex; last < 44098 || last > 44099 {
		t.Fatalf("last source index=%d", last)
	}
}

func TestNormalizeBitDepthScaling(t *testing.T) {
	// 16-bit full scale into 24-bit must scale by 256.
	src := []int32{32767, -32768, 0, 0}
	cfg := Config{
		SourceRate: 48000, SourceBits: 16, SourceChan: 2,
		TargetRate: 48000, TargetBits: 24, TargetChan: 2,
		ChannelMap: []int{0, 1},
	}
	res, err := Normalize(src, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Frames[0].Samples[0]; got != 32767*256 {
		t.Fatalf("positive scale=%d want %d", got, 32767*256)
	}
}

func TestNormalizeCountsClipping(t *testing.T) {
	src := []int32{1 << 23, 0, 0, 0} // 24-bit value above a 16-bit ceiling
	cfg := Config{
		SourceRate: 48000, SourceBits: 24, SourceChan: 1,
		TargetRate: 48000, TargetBits: 16, TargetChan: 1,
		ChannelMap: []int{0},
	}
	res, err := Normalize(src, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.ClipFrames != 1 {
		t.Fatalf("clip frames=%d want 1", res.ClipFrames)
	}
	if res.Frames[0].Samples[0] != int32(FullScale(16)) {
		t.Fatalf("clipped value=%d", res.Frames[0].Samples[0])
	}
}

func TestNormalizeRejectsBadConfig(t *testing.T) {
	cases := map[string]func(*Config){
		"dup_target":   func(c *Config) { c.ChannelMap = []int{0, 0, 2, 3} },
		"unmapped":     func(c *Config) { c.ChannelMap = []int{0, 1, 2, 2} },
		"map_len":      func(c *Config) { c.ChannelMap = []int{0, 1} },
		"out_of_range": func(c *Config) { c.ChannelMap = []int{0, 1, 2, 9} },
		"bits":         func(c *Config) { c.TargetBits = 20 },
		"zero_rate":    func(c *Config) { c.TargetRate = 0 },
		"chan":         func(c *Config) { c.SourceChan = 0 },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			c := cfg48()
			mut(&c)
			if _, err := Normalize(ramp(4, 4), c); err == nil {
				t.Fatal("expected failure")
			}
		})
	}
}

func TestNormalizeUnalignedInput(t *testing.T) {
	_, err := Normalize([]int32{1, 2, 3}, cfg48())
	if err == nil || fault.KindOf(err) != fault.KindFormat {
		t.Fatalf("want format error, got %v", err)
	}
}

func TestSourceBounds(t *testing.T) {
	src := make([]int32, 44100*4)
	cfg := cfg48()
	cfg.SourceRate = 44100
	res, err := Normalize(src, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, e := res.SourceBounds(0, len(res.Frames))
	if s != 0 || e != 44100 {
		t.Fatalf("bounds=[%d,%d) want [0,44100)", s, e)
	}
	mid, _ := res.SourceBounds(24000, 24001)
	if mid < 22049 || mid > 22051 {
		t.Fatalf("mid source index=%d want ~22050", mid)
	}
}
