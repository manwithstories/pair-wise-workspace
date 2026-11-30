package main

import (
	"testing"

	"archive/internal/timeline"
)

// TestPipelineEndToEnd 跨解析、索引、合轨链路验证恢复结果：
// 注入全部故障后，恢复率、同步误差、续跑哈希与帧数须达验收阈值。
func TestPipelineEndToEnd(t *testing.T) {
	faults := map[string]bool{
		"drift": true, "wrap": true, "drop": true,
		"truncated": true, "index-stale": true,
	}
	res, err := runPipeline(pipeConfig{
		dir: t.TempDir(), seed: 42, tracks: 4, frames: 600,
		faults: faults, resume: true, writeFrames: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := res.report
	if r.Frames != 600 {
		t.Fatalf("frames=%d", r.Frames)
	}
	if r.SyncErrorMs > 20 {
		t.Fatalf("sync_error_ms=%v", r.SyncErrorMs)
	}
	if r.PacketRecoveryRate < 0.95 {
		t.Fatalf("recovery=%v", r.PacketRecoveryRate)
	}
	if !r.IndexRebuilt {
		t.Fatal("过期索引应触发重建")
	}
	if !r.ResumeHashEqual {
		t.Fatal("续跑产物哈希应与完整执行一致")
	}
	if r.Failures != 0 {
		t.Fatalf("failures=%d", r.Failures)
	}
	if r.CorruptionsRecovered != r.CorruptionsTotal {
		t.Fatalf("recovered=%d total=%d", r.CorruptionsRecovered, r.CorruptionsTotal)
	}
	// 每类故障都应有对应的已恢复异常记录，且可定位源位置。
	kinds := map[timeline.Kind]bool{}
	for _, is := range res.issues {
		kinds[is.Kind] = true
	}
	for _, k := range []timeline.Kind{
		timeline.KindStaleIndex, timeline.KindWrap, timeline.KindDrift,
		timeline.KindTruncated, timeline.KindDropped,
	} {
		if !kinds[k] {
			t.Fatalf("缺少异常类别 %s", k)
		}
	}
}

// TestPipelineDeterministic 同一 seed 两次执行，帧清单哈希一致。
func TestPipelineDeterministic(t *testing.T) {
	run := func() string {
		res, err := runPipeline(pipeConfig{
			dir: t.TempDir(), seed: 7, tracks: 3, frames: 200,
			faults: map[string]bool{"drift": true, "wrap": true},
			resume: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.manifestHash
	}
	if run() != run() {
		t.Fatal("重复执行帧哈希应一致")
	}
}
