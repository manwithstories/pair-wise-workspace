package audio

import (
	"medialine/internal/timeline"
	"testing"
)

func TestNormalizeKnownLayoutAndRate(t *testing.T) {
	tr := &timeline.Track{ID: "a1", Kind: timeline.KindAudio, SampleRate: 44100, Layout: "stereo"}
	res, err := NormalizeTrack(tr, Target{Layout: "5.1", Rate: 48000})
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if res.Degraded || res.DstLayout != "5.1" || res.DstRate != 48000 {
		t.Fatalf("规范化结果异常: %+v", res)
	}
}

func TestNormalizeUnknownLayoutDegrades(t *testing.T) {
	tr := &timeline.Track{ID: "a2", Kind: timeline.KindAudio, SampleRate: 48000, Layout: "ambisonic-4"}
	res, err := NormalizeTrack(tr, Target{Layout: "stereo", Rate: 48000})
	if err != nil {
		t.Fatalf("未知布局不应报错: %v", err)
	}
	if !res.Degraded || res.DstLayout != "ambisonic-4" || res.DstRate != 48000 {
		t.Fatalf("未知布局必须原样保留并标记降级: %+v", res)
	}
}

func TestNormalizeRejectsBadTarget(t *testing.T) {
	tr := &timeline.Track{ID: "a3", Kind: timeline.KindAudio, SampleRate: 48000, Layout: "mono"}
	if _, err := NormalizeTrack(tr, Target{Layout: "nope", Rate: 48000}); err == nil {
		t.Fatal("未知目标布局应拒绝")
	}
	if _, err := NormalizeTrack(tr, Target{Layout: "mono", Rate: 200000}); err == nil {
		t.Fatal("越界目标采样率应拒绝")
	}
}

func TestResampleFrames(t *testing.T) {
	// 48000 -> 24000，1000 帧应换算为 500。
	got, err := ResampleFrames(1000, 48000, 24000)
	if err != nil || got != 500 {
		t.Fatalf("重采样换算错误: got=%d err=%v", got, err)
	}
	// 整数溢出必须被拒绝。
	if _, err := ResampleFrames(1<<62, 48000, 192000); err == nil || timeline.IsInternal(err) {
		t.Fatalf("溢出应返回输入类错误，得到 %v", err)
	}
}
