package stream

import (
	"errors"
	"path/filepath"
	"strconv"
	"testing"
)

func hashOf(frame int64) (string, error) {
	return strconv.FormatInt(frame*2654435761%1000000007, 16), nil
}

func TestRunFull(t *testing.T) {
	res, err := Run(Options{TotalFrames: 50, Chunk: 4, CheckpointEvery: 10}, hashOf)
	if err != nil {
		t.Fatal(err)
	}
	if res.Processed != 50 || res.FinalHash == "" {
		t.Fatalf("res=%+v", res)
	}
	if len(res.LatencyMs) != 50 {
		t.Fatalf("latencies=%d", len(res.LatencyMs))
	}
}

func TestRunDeterministic(t *testing.T) {
	r1, _ := Run(Options{TotalFrames: 30}, hashOf)
	r2, _ := Run(Options{TotalFrames: 30}, hashOf)
	if r1.FinalHash != r2.FinalHash {
		t.Fatal("重复执行哈希应一致")
	}
}

func TestInterruptAndResume(t *testing.T) {
	dir := t.TempDir()
	cp := filepath.Join(dir, "cp.json")
	opts := Options{
		TotalFrames: 100, Chunk: 4, CheckpointEvery: 5,
		CheckpointPath: cp, InterruptAt: 60,
	}
	r1, err := Run(opts, hashOf)
	if !errors.Is(err, ErrInterrupt) || !r1.Interrupted {
		t.Fatalf("应中断: %v %+v", err, r1)
	}
	if r1.Processed != 60 {
		t.Fatalf("中断前提交帧数=%d", r1.Processed)
	}

	opts.Resume = true
	opts.InterruptAt = -1
	r2, err := Run(opts, hashOf)
	if err != nil {
		t.Fatal(err)
	}
	// 最近完整检查点在帧 55（Next=56），从该处续跑。
	if r2.ResumedFrom != 56 {
		t.Fatalf("续跑起点=%d", r2.ResumedFrom)
	}
	if r2.Processed != 44 {
		t.Fatalf("续跑处理帧数=%d", r2.Processed)
	}

	ref, _ := Run(Options{TotalFrames: 100}, hashOf)
	if r2.FinalHash != ref.FinalHash {
		t.Fatalf("续跑哈希应与完整执行一致: %s != %s", r2.FinalHash, ref.FinalHash)
	}
}

func TestHandlerFailureCounted(t *testing.T) {
	bad := func(frame int64) (string, error) {
		if frame == 3 {
			return "", errors.New("boom")
		}
		return hashOf(frame)
	}
	res, err := Run(Options{TotalFrames: 10}, bad)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failures != 1 || res.Processed != 10 {
		t.Fatalf("失败应计数且不中断: %+v", res)
	}
	// 失败帧哈希确定，重跑一致。
	res2, _ := Run(Options{TotalFrames: 10}, bad)
	if res.FinalHash != res2.FinalHash {
		t.Fatal("含失败帧的执行仍应确定")
	}
}
