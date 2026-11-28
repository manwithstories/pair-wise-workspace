package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"bcastq/internal/isobmff"
	"bcastq/internal/media"
	"bcastq/internal/synth"
)

func testConfig() Config {
	return Config{
		MaxDriftTick: 20, // 公共时基 1000 => 20ms
		Concurrency:  2,
		LengthSize:   4,
		Limits:       isobmff.DefaultLimits,
		Targets:      map[string]int64{},
	}
}

func writeCase(t *testing.T, dir, name string, s synth.Spec) string {
	t.Helper()
	data, _ := synth.MP4(s)
	p := filepath.Join(dir, name+".mp4")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAnalyzeCleanRemuxAndReuse(t *testing.T) {
	root := t.TempDir()
	srcPath := writeCase(t, root, "clean", synth.Spec{Kind: synth.KindClean})
	common := media.Rat{Num: 1000, Den: 1}
	o, faults := AnalyzeOne(srcPath, common, 4, isobmff.DefaultLimits)
	if len(faults) != 0 {
		t.Fatalf("clean analyze faults: %v", faults)
	}
	if o.Ladder.GOP.KeyframeCount == 0 || o.Ladder.GOP.DamagedMillis != 0 {
		t.Fatalf("clean gop wrong: %+v", o.Ladder.GOP)
	}
	cfg := testConfig()
	dir := RunDir{
		Root: root, OutputDir: filepath.Join(root, "out"),
		StateDir:   filepath.Join(root, "state"),
		ReportPath: filepath.Join(root, "lineage.jsonl"),
	}
	inputs := []Input{{Name: "clean", Path: srcPath, TargetBPS: o.ActualBPS}}
	_, _, allFaults, interrupted := Run(inputs, cfg, common, dir)
	if interrupted || len(allFaults) != 0 {
		t.Fatalf("clean run faults=%v interrupted=%v", allFaults, interrupted)
	}
	// 产物存在且唯一。
	matches, _ := filepath.Glob(filepath.Join(dir.OutputDir, "*.mp4"))
	if len(matches) != 1 {
		t.Fatalf("want 1 output, got %v", matches)
	}
	// 重跑：应复用检查点，不产生第二个产物。
	_, _, faults2, interrupted2 := Run(inputs, cfg, common, dir)
	if interrupted2 || len(faults2) != 0 {
		t.Fatalf("retry faults=%v", faults2)
	}
	matches2, _ := filepath.Glob(filepath.Join(dir.OutputDir, "*.mp4"))
	if len(matches2) != 1 {
		t.Fatalf("retry created duplicate output: %v", matches2)
	}
}

func TestDamagedMaterialRejected(t *testing.T) {
	root := t.TempDir()
	srcPath := writeCase(t, root, "trunc", synth.Spec{Kind: synth.KindTruncated})
	common := media.Rat{Num: 1000, Den: 1}
	o, faults := AnalyzeOne(srcPath, common, 4, isobmff.DefaultLimits)
	if !faults.HasCode(media.FaultBoxTruncated) {
		t.Fatalf("truncated not detected: %v", faults.Codes())
	}
	cfg := testConfig()
	dir := RunDir{
		OutputDir: filepath.Join(root, "out"), StateDir: filepath.Join(root, "state"),
		ReportPath: filepath.Join(root, "lineage.jsonl"),
	}
	_, _, allFaults, _ := Run([]Input{{Name: "trunc", Path: srcPath}}, cfg, common, dir)
	if !allFaults.HasCode(media.FaultBoxTruncated) {
		t.Fatalf("run must surface truncation: %v", allFaults.Codes())
	}
	// 损坏素材不得产生交付产物。
	if matches, _ := filepath.Glob(filepath.Join(dir.OutputDir, "*.mp4")); len(matches) != 0 {
		t.Fatalf("damaged material produced deliverable: %v", matches)
	}
	if o.Name == "" {
		t.Fatal("outcome name empty")
	}
}

func TestNALFaultDetected(t *testing.T) {
	root := t.TempDir()
	srcPath := writeCase(t, root, "nal", synth.Spec{Kind: synth.KindNAL})
	common := media.Rat{Num: 1000, Den: 1}
	_, faults := AnalyzeOne(srcPath, common, 4, isobmff.DefaultLimits)
	if !faults.HasCode(media.FaultNALLengthInvalid) {
		t.Fatalf("NAL fault not detected: %v", faults.Codes())
	}
}

func TestInterruptAfterCheckpoint(t *testing.T) {
	root := t.TempDir()
	srcPath := writeCase(t, root, "clean", synth.Spec{Kind: synth.KindClean})
	common := media.Rat{Num: 1000, Den: 1}
	cfg := testConfig()
	dir := RunDir{
		OutputDir: filepath.Join(root, "out"), StateDir: filepath.Join(root, "state"),
		ReportPath: filepath.Join(root, "lineage.jsonl"),
		Interrupt: &Interrupt{Enabled: true, RepName: "clean"},
	}
	inputs := []Input{{Name: "clean", Path: srcPath}}
	_, _, _, interrupted := Run(inputs, cfg, common, dir)
	if !interrupted {
		t.Fatal("interrupt hook should fire after checkpoint commit")
	}
	// 检查点已落盘，重跑复用且无重复产物。
	dir2 := RunDir{
		OutputDir: dir.OutputDir, StateDir: dir.StateDir,
		ReportPath: filepath.Join(root, "lineage2.jsonl"),
	}
	_, _, faults, interrupted2 := Run(inputs, cfg, common, dir2)
	if interrupted2 || len(faults) != 0 {
		t.Fatalf("retry after interrupt: %v", faults)
	}
	matches, _ := filepath.Glob(filepath.Join(dir.OutputDir, "*.mp4"))
	if len(matches) != 1 {
		t.Fatalf("post-interrupt outputs=%v want 1", matches)
	}
}
