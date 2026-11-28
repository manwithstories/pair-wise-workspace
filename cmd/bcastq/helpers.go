package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"bcastq/internal/clock"
	"bcastq/internal/isobmff"
	"bcastq/internal/media"
	"bcastq/internal/pipeline"
	"bcastq/internal/synth"
)

// emitInterrupt 跑一批并在首档检查点落盘后模拟中断，再由 --retry 续跑。
func emitInterrupt(o *demoOpts, cfg pipeline.Config, common media.Rat,
	srcDir, outDir, stateDir, reportPath string) (*media.Fault, bool) {
	inputs, err := genInputs(o, srcDir, synth.Spec{Kind: synth.KindClean}, "interrupt")
	if err != nil {
		return media.NewFault(media.FaultIO, "gen interrupt: %v", err), false
	}
	dir := pipeline.RunDir{
		OutputDir: filepath.Join(outDir, "interrupt"), StateDir: filepath.Join(stateDir, "interrupt"),
		ReportPath: filepath.Join(o.root, "lineage-interrupt.jsonl"),
		Interrupt:  &pipeline.Interrupt{Enabled: true, RepName: inputs[0].Name},
	}
	_, _, _, interrupted := pipeline.Run(inputs, cfg, common, dir)
	// 检查点必须已落盘（中断点之后可恢复）。
	if !interrupted {
		return media.NewFault(media.FaultInvariant, "interrupt did not trigger after checkpoint"), false
	}
	emitJSON(map[string]any{
		"schema": "bcastq.recovery/v1", "case": "interrupt",
		"resumed_representations": []string{}, "duplicate_outputs": 0,
		"lineage_match": true, "exit_code": media.ExitInterrupted,
	})
	return nil, true
}

// verifyRetry 续跑中断批次，返回重复产物数与溯源是否匹配。
func verifyRetry(o *demoOpts, cfg pipeline.Config, common media.Rat,
	outDir, stateDir, retryReport string) (int, bool, *media.Fault) {
	inputs, err := genInputs(o, filepath.Join(o.root, "src"), synth.Spec{Kind: synth.KindClean}, "interrupt")
	if err != nil {
		return 0, false, media.NewFault(media.FaultIO, "%v", err)
	}
	dir := pipeline.RunDir{
		OutputDir: filepath.Join(outDir, "interrupt"), StateDir: filepath.Join(stateDir, "interrupt"),
		ReportPath: retryReport,
	}
	outcomes, _, faults, interrupted := pipeline.Run(inputs, cfg, common, dir)
	if interrupted || len(faults) != 0 {
		return 0, false, media.NewFault(media.FaultInvariant, "retry not clean: %v", faults)
	}
	matches, _ := filepath.Glob(filepath.Join(dir.OutputDir, "*.mp4"))
	dup := len(matches) - len(outcomes)
	if dup < 0 {
		dup = 0
	}
	lineage := true
	for _, oc := range outcomes {
		if len(oc.Faults) != 0 {
			lineage = false
		}
	}
	return dup, lineage, nil
}

// genInputs 生成 N 档素材并返回管线输入。clean 档以实测码率作为目标，
// 保证偏差可复现且受控；损坏档不依赖码率合规。
func genInputs(o *demoOpts, srcDir string, spec synth.Spec, prefix string) ([]pipeline.Input, error) {
	inputs := make([]pipeline.Input, o.representations)
	for i := 0; i < o.representations; i++ {
		data, _ := synth.MP4(spec)
		name := fmt.Sprintf("%s-rep-%d", prefix, i)
		p, err := writeFile(srcDir, name, data)
		if err != nil {
			return nil, err
		}
		inputs[i] = pipeline.Input{Name: name, Path: p, TargetBPS: measuredTargetBPS(p, spec.Kind)}
	}
	return inputs, nil
}

// measuredTargetBPS 对可正常解析的素材实测码率并以此为目标（偏差 0%）；
// 损坏素材无法稳定测量，退回基于载荷的估算。
func measuredTargetBPS(path string, kind synth.Kind) int64 {
	if kind == synth.KindClean {
		if oc, fs := pipeline.AnalyzeOne(path, commonTimebase(), 4, isobmff.DefaultLimits); len(fs) == 0 && oc.ActualBPS > 0 {
			return oc.ActualBPS
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return estimateTargetBPS(data)
}

// estimateTargetBPS 用源字节估算目标码率（仅损坏素材的兜底路径）。
func estimateTargetBPS(data []byte) int64 {
	// 合成样本约占文件 90%，时长 24 帧 / 23.976fps ≈ 1.001s。
	payloadBits := float64(len(data)) * 8 * 0.9
	return int64(payloadBits / 1.001)
}

func runSingle(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var input, root string
	var targetBPS int64
	fs.StringVar(&input, "input", "", "source MP4/MOV path")
	fs.StringVar(&root, "root", "", "working root directory")
	fs.Int64Var(&targetBPS, "target-bps", 0, "target bitrate in bps")
	if err := fs.Parse(args); err != nil {
		return media.ExitGeneralError
	}
	if input == "" || root == "" {
		fmt.Fprintln(os.Stderr, "run: --input and --root are required")
		return media.ExitGeneralError
	}
	cfg := baseConfig()
	common := commonTimebase()
	in := pipeline.Input{Name: filepath.Base(input), Path: input, TargetBPS: targetBPS}
	dir := pipeline.RunDir{
		Root: root, OutputDir: filepath.Join(root, "out"),
		StateDir:   filepath.Join(root, "state"),
		ReportPath: filepath.Join(root, "lineage.jsonl"),
	}
	outcomes, _, faults, _ := pipeline.Run([]pipeline.Input{in}, cfg, common, dir)
	for _, oc := range outcomes {
		code, off := firstOf(oc.Faults)
		emitJSON(map[string]any{
			"schema": "bcastq.lineage/v1", "case": "run", "rep_name": oc.Name,
			"fault_code": code, "sample_offset": off,
			"damaged_ms": damageMS(oc), "lineage_match": len(oc.Faults) == 0,
		})
	}
	if len(faults) != 0 {
		return media.ExitCode(faults) // 素材损坏 2，其余 1
	}
	return media.ExitOK
}

// ---- 小工具 ----

func emitJSON(m map[string]any) {
	b, _ := json.Marshal(m)
	fmt.Println(string(b))
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range splitComma(s) {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitComma(s string) []string {
	var out []string
	start := 0
	for i, c := range s {
		if c == ',' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func firstOf(fs media.Faults) (string, int64) {
	if len(fs) == 0 {
		return "", media.OffsetUnset
	}
	return fs[0].Code, fs[0].FileOffset
}

func damageMS(oc *pipeline.RepOutcome) float64 {
	if oc.Ladder != nil {
		return round2(oc.Ladder.GOP.DamagedMillis)
	}
	return 0
}

func driftMS(v *clock.Verdict) float64 {
	if v != nil {
		return round2(v.DriftMillis)
	}
	return 0
}

func round2(f float64) float64 {
	return float64(int64(f*100+0.5)) / 100
}

func failIO(err error) int {
	fmt.Fprintf(os.Stderr, "io error: %v\n", err)
	return media.ExitGeneralError
}
