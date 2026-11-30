package pipeline

import (
	"path/filepath"
	"testing"

	"medialine/internal/audio"
	"medialine/internal/segment"
	"medialine/internal/timeline"
)

func goodTimeline() *timeline.Timeline {
	return &timeline.Timeline{
		TimeBase: timeline.TimeBase{Rate: 90000},
		Tracks: []timeline.Track{
			{
				ID: "v1", Kind: timeline.KindVideo, Priority: 10,
				Clips: []timeline.Clip{
					{ID: "c1", Start: 100, End: 300, Source: "src-a",
						Keyframes: []int64{0, 100}, Color: timeline.ColorMeta{Range: "limited", Primaries: "bt709", Transfer: "sdr"}},
					{ID: "c2", Start: 400, End: 600, Source: "src-b",
						Color: timeline.ColorMeta{Range: "limited", Primaries: "bt709", Transfer: "sdr"}},
				},
				Transitions: []timeline.Transition{
					{ID: "x1", FromClip: "c1", ToClip: "c2", Start: 300, End: 400},
				},
			},
			{
				ID: "a1", Kind: timeline.KindAudio, Priority: 5, SampleRate: 48000, Layout: "stereo",
				Clips: []timeline.Clip{{ID: "c3", Start: 100, End: 600, Source: "src-a"}},
			},
		},
	}
}

func audioNormalizeTarget() audio.Target {
	return audio.Target{Layout: "stereo", Rate: 48000}
}

func baseConfig(t *testing.T, dir string) Config {
	t.Helper()
	return Config{
		Timeline: goodTimeline(),
		Packets: PacketMap{
			"v1": []timeline.Packet{
				{Seq: 1, PTS: 100, Source: "src-a"},
				{Seq: 2, PTS: 200, Dup: true, Source: "src-a"},
				{Seq: 3, PTS: 200, Source: "src-a"},
			},
		},
		AudioTarget:   audioNormalizeTarget(),
		CheckpointDir: dir,
	}
}

func TestRunFullAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	cfg := baseConfig(t, filepath.Join(dir, "cp1"))
	res, err := Run(cfg)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Index == nil || len(res.Hashes) != 4 { // v1: c1,c2,x1；a1: c3
		t.Fatalf("产物不完整: index=%v hashes=%d", res.Index != nil, len(res.Hashes))
	}
	// 重复运行（全新检查点）得到相同哈希与索引长度。
	cfg2 := baseConfig(t, filepath.Join(dir, "cp2"))
	res2, err := Run(cfg2)
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if !sameHashes(res.Hashes, res2.Hashes) || res.Index.Len() != res2.Index.Len() {
		t.Fatal("重复运行产物不一致")
	}
	// 独立核验哈希。
	var segs []segment.Segment
	for i := range cfg.Timeline.Tracks {
		segs = append(segs, segmentsOfTrack(&cfg.Timeline.Tracks[i])...)
	}
	matched, mismatch, err := segment.VerifySet(segs, res.Hashes)
	if err != nil || matched != len(res.Hashes) || len(mismatch) != 0 {
		t.Fatalf("独立核验失败: matched=%d mismatch=%v err=%v", matched, mismatch, err)
	}
}

func TestCheckpointInterruptAndRecover(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cp")
	cfg := baseConfig(t, dir)
	cfg.FailAfter = StageRepair
	if _, err := Run(cfg); err != ErrInterrupted {
		t.Fatalf("期望中断错误，得到 %v", err)
	}
	// 恢复运行：从最后完整阶段继续，最终成功且标记 Recovered。
	cfg.FailAfter = ""
	res, err := Run(cfg)
	if err != nil {
		t.Fatalf("恢复运行失败: %v", err)
	}
	if !res.Recovered {
		t.Fatal("恢复运行应标记 Recovered")
	}
	if len(res.Hashes) != 4 || res.Index == nil {
		t.Fatal("恢复后产物不完整")
	}
}

func TestRunPropagatesInputError(t *testing.T) {
	cfg := baseConfig(t, "")
	// 构造无法修复的倒退时间戳（非回绕、超容差）。
	cfg.Packets["v1"] = []timeline.Packet{
		{Seq: 1, PTS: 1000, Source: "src-a"},
		{Seq: 2, PTS: 100, Source: "src-a"},
	}
	_, err := Run(cfg)
	if err == nil || timeline.IsInternal(err) {
		t.Fatalf("期望输入类错误传播，得到 %v", err)
	}
}

func sameHashes(a, b []segment.Hash) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
