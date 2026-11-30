package index

import (
	"testing"
	"time"

	"medialine/internal/timeline"
)

// TestBuild10MinTimelinePerformance 验证 10 分钟时间线在 2 秒内完成索引构建。
func TestBuild10MinTimelinePerformance(t *testing.T) {
	const (
		rate     int64 = 90000
		tenMin         = 10 * 60 * rate // 10 分钟的 ticks
		frameGap       = rate / 30      // 30fps 关键帧间隔
	)
	// 单视频轨覆盖整段 10 分钟，关键帧按帧率密集分布。
	var kf []int64
	for off := int64(0); off < tenMin; off += frameGap {
		kf = append(kf, off)
	}
	tl := &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: rate},
		Tracks: []timeline.Track{{
			ID: "perf", Kind: timeline.KindVideo,
			Clips: []timeline.Clip{{ID: "c0", Start: 0, End: tenMin, Source: "perf-src", Keyframes: kf}},
		}},
	}
	start := time.Now()
	ix, err := Build(tl)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if ix.Len() != len(kf)+1 { // 关键帧 + 剪辑终点边界
		t.Fatalf("索引项数异常: got=%d want=%d", ix.Len(), len(kf)+1)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("10 分钟索引构建耗时 %v 超过 2s 目标（索引项=%d）", elapsed, ix.Len())
	}
	t.Logf("10 分钟时间线 %d 索引项，构建耗时 %v", ix.Len(), elapsed)
}
