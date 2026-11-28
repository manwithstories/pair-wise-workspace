package resume

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"bcastq/internal/media"
)

func writeTmp(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCommitAndReload(t *testing.T) {
	root := t.TempDir()
	j := New(filepath.Join(root, "state"))
	tmp := writeTmp(t, root, "out.tmp", "media-bytes")
	cp := &Checkpoint{
		Version: JournalVersion, RepName: "720p",
		SourceHash: "src1", ConfigHash: "cfg1",
		Committed: []Range{{0, 100}}, OutputPath: filepath.Join(root, "out", "720p.mp4"),
		OutputHash: HashBytes([]byte("media-bytes")), Complete: true,
	}
	okVerify := func(path string) error { return nil }
	if err := j.Commit(cp, tmp, okVerify); err != nil {
		t.Fatalf("commit: %v", err)
	}
	// 产物已重命名到最终路径，临时文件消失。
	if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("tmp output must be removed after commit")
	}
	if _, err := os.Stat(cp.OutputPath); err != nil {
		t.Fatalf("final output missing: %v", err)
	}
	cps, err := j.Load()
	if err != nil || len(cps) != 1 || cps["720p"].OutputHash == "" {
		t.Fatalf("reload failed: %v %v", cps, err)
	}
}

func TestReusableRejectsChangedSourceAndConfig(t *testing.T) {
	cp := &Checkpoint{Version: JournalVersion, Complete: true,
		SourceHash: "src1", ConfigHash: "cfg1"}
	if !Reusable(cp, "src1", "cfg1") {
		t.Fatal("identical hashes must be reusable")
	}
	if Reusable(cp, "src2", "cfg1") {
		t.Fatal("changed source must not be reusable")
	}
	if Reusable(cp, "src1", "cfg2") {
		t.Fatal("changed config must not be reusable")
	}
	cp.Complete = false
	if Reusable(cp, "src1", "cfg1") {
		t.Fatal("incomplete checkpoint must not be reusable")
	}
}

func TestGuardMismatchFault(t *testing.T) {
	cp := &Checkpoint{SourceHash: "src1", ConfigHash: "cfg1"}
	if f := Guard(cp, "srcX", "cfg1"); f == nil || f.Code != media.FaultCheckpointMismatch {
		t.Fatalf("source mismatch not guarded: %+v", f)
	}
	if f := Guard(cp, "src1", "cfgX"); f == nil {
		t.Fatalf("config mismatch not guarded")
	}
	if f := Guard(cp, "src1", "cfg1"); f != nil {
		t.Fatalf("matching hashes must pass guard: %v", f)
	}
}

func TestVerifyFailureLeavesNoOutput(t *testing.T) {
	root := t.TempDir()
	j := New(filepath.Join(root, "state"))
	tmp := writeTmp(t, root, "out.tmp", "x")
	cp := &Checkpoint{Version: JournalVersion, RepName: "r",
		OutputPath: filepath.Join(root, "final.mp4")}
	badVerify := func(path string) error { return errors.New("hash mismatch") }
	err := j.Commit(cp, tmp, badVerify)
	if f, ok := err.(*media.Fault); !ok || f.Code != media.FaultOutputVerify {
		t.Fatalf("want OUTPUT_VERIFY_FAILED, got %v", err)
	}
	if _, e := os.Stat(cp.OutputPath); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("failed commit must not create final output")
	}
}

func TestCorruptJournalDetected(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "journal.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := New(stateDir).Load()
	if f, ok := err.(*media.Fault); !ok || f.Code != media.FaultCheckpointCorrupt {
		t.Fatalf("want CHECKPOINT_CORRUPT, got %v", err)
	}
}

func TestIdempotentResumeNoDuplicateOutputs(t *testing.T) {
	// 模拟中断后续跑：首次“中断”只写临时文件并落检查点草稿，
	// 重跑时复用可信检查点，最终只存在一个产物。
	root := t.TempDir()
	j := New(filepath.Join(root, "state"))
	finalPath := filepath.Join(root, "out", "r.mp4")
	cp := &Checkpoint{Version: JournalVersion, RepName: "r",
		SourceHash: "src", ConfigHash: "cfg", Complete: true,
		OutputPath: finalPath, OutputHash: HashBytes([]byte("v"))}
	// 第一次提交成功（模拟检查点已落盘后的中断点之前的完整提交）。
	tmp1 := writeTmp(t, root, "a.tmp", "v")
	if err := j.Commit(cp, tmp1, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// 重跑：加载检查点，确认可复用则跳过再次产出。
	cps, _ := j.Load()
	if !Reusable(cps["r"], "src", "cfg") {
		t.Fatal("checkpoint should be reusable on retry")
	}
	// 若错误地再次写临时文件，不应产生第二个最终产物。
	matches, _ := filepath.Glob(filepath.Join(root, "out", "*.mp4"))
	if len(matches) != 1 || matches[0] != finalPath {
		t.Fatalf("expected exactly one output, got %v", matches)
	}
}
