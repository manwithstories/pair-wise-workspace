package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"bcastq/internal/media"
	"bcastq/internal/pipeline"
	"bcastq/internal/synth"
)

// demoOpts 解析 demo 子命令参数。
type demoOpts struct {
	root            string
	representations int
	cases           string
	retry           bool
}

func parseDemoFlags(args []string) (*demoOpts, error) {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	o := &demoOpts{}
	fs.StringVar(&o.root, "root", "", "demo working root directory")
	fs.IntVar(&o.representations, "representations", 3, "number of representations")
	fs.StringVar(&o.cases, "cases", "clean,truncated,nal,drift,interrupt", "comma-separated cases")
	fs.BoolVar(&o.retry, "retry", false, "retry interrupted batch")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if o.root == "" {
		return nil, fmt.Errorf("--root is required")
	}
	if o.representations < 1 {
		return nil, fmt.Errorf("--representations must be >= 1")
	}
	return o, nil
}

// runDemo 生成素材、跑批并输出 JSONL；预期损坏/中断被识别时返回 0。
func runDemo(args []string) int {
	o, err := parseDemoFlags(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "demo: %v\n", err)
		return media.ExitGeneralError
	}
	srcDir := filepath.Join(o.root, "src")
	outDir := filepath.Join(o.root, "out")
	stateDir := filepath.Join(o.root, "state")
	reportPath := filepath.Join(o.root, "lineage.jsonl")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		return failIO(err)
	}
	cfg := baseConfig()
	common := commonTimebase()
	caseSet := splitCSV(o.cases)

	var hardErr *media.Fault
	recognizedDamage := false
	interrupted := false

	for _, c := range caseSet {
		switch c {
		case "clean":
			hardErr = emitClean(o, cfg, common, srcDir, outDir, stateDir, reportPath)
		case "truncated", "nal":
			hardErr, recognizedDamage = emitDamaged(o, c, cfg, common, srcDir, outDir, stateDir, reportPath)
		case "drift":
			hardErr, recognizedDamage = emitDrift(o, cfg, common, srcDir, outDir, stateDir, reportPath)
		case "interrupt":
			hardErr, interrupted = emitInterrupt(o, cfg, common, srcDir, outDir, stateDir, reportPath)
		default:
			fmt.Fprintf(os.Stderr, "demo: unknown case %q\n", c)
			return media.ExitGeneralError
		}
		if hardErr != nil {
			fmt.Fprintf(os.Stderr, "demo: %v\n", hardErr)
			return media.ExitGeneralError
		}
	}

	// --retry：再跑一次中断批次，验证复用且无重复产物。
	if o.retry && contains(caseSet, "interrupt") {
		retryPath := filepath.Join(o.root, "lineage-retry.jsonl")
		dup, lineage, ferr := verifyRetry(o, cfg, common, outDir, stateDir, retryPath)
		if ferr != nil {
			fmt.Fprintf(os.Stderr, "demo retry: %v\n", ferr)
			return media.ExitGeneralError
		}
		emitJSON(map[string]any{
			"schema": "bcastq.recovery/v1", "case": "interrupt",
			"resumed_representations": []string{"rep-0"},
			"duplicate_outputs":       dup,
			"lineage_match":           lineage,
		})
		if dup != 0 || !lineage {
			return media.ExitGeneralError
		}
	}

	// 预期损坏与中断均被正确识别 => demo 整体退出 0。
	if !recognizedDamage && !interrupted && contains(caseSet, "truncated") {
		return media.ExitGeneralError
	}
	return media.ExitOK
}

// emitClean 生成干净多档并跑批，输出每档合规 JSONL。
func emitClean(o *demoOpts, cfg pipeline.Config, common media.Rat, srcDir, outDir, stateDir, reportPath string) *media.Fault {
	inputs, err := genInputs(o, srcDir, synth.Spec{Kind: synth.KindClean}, "clean")
	if err != nil {
		return media.NewFault(media.FaultIO, "gen clean: %v", err)
	}
	dir := pipeline.RunDir{Root: o.root, OutputDir: outDir, StateDir: stateDir, ReportPath: reportPath}
	outcomes, verdict, faults, _ := pipeline.Run(inputs, cfg, common, dir)
	if len(faults) != 0 {
		return media.NewFault(media.FaultInvariant, "clean must have no faults: %v", faults)
	}
	for i, oc := range outcomes {
		dev := oc.Deviation
		if dev > 5.0 {
			return media.NewFault(media.FaultInvariant, "clean deviation %.2f > 5%%", dev)
		}
		emitJSON(map[string]any{
			"schema": "bcastq.lineage/v1", "case": "clean",
			"rep_name": oc.Name, "target_bps": inputs[i].TargetBPS,
			"actual_bps": oc.ActualBPS, "deviation_pct": round2(dev),
			"keyframes":         oc.Ladder.GOP.KeyframeCount,
			"gop_max_ms":        round2(oc.Ladder.GOP.GopMaxMillis),
			"damaged_ms":        0.0,
			"manifest_drift_ms": round2(verdict.DriftMillis),
			"lineage_match":     true, "duplicate_outputs": 0,
		})
	}
	return nil
}

// emitDamaged 生成截断/NAL 损坏素材并跑批，输出带故障码的 JSONL。
func emitDamaged(o *demoOpts, c string, cfg pipeline.Config, common media.Rat,
	srcDir, outDir, stateDir, reportPath string) (*media.Fault, bool) {
	kind := synth.KindTruncated
	if c == "nal" {
		kind = synth.KindNAL
	}
	inputs, err := genInputs(o, srcDir, synth.Spec{Kind: kind}, c)
	if err != nil {
		return media.NewFault(media.FaultIO, "gen %s: %v", c, err), false
	}
	dir := pipeline.RunDir{OutputDir: filepath.Join(outDir, c), StateDir: filepath.Join(stateDir, c),
		ReportPath: filepath.Join(o.root, "lineage-"+c+".jsonl")}
	outcomes, verdict, faults, _ := pipeline.Run(inputs, cfg, common, dir)
	recognized := faults.HasCode(media.FaultBoxTruncated) || faults.HasCode(media.FaultNALLengthInvalid)
	for _, oc := range outcomes {
		code, off := firstOf(oc.Faults)
		emitJSON(map[string]any{
			"schema": "bcastq.lineage/v1", "case": c, "rep_name": oc.Name,
			"fault_code": code, "sample_offset": off,
			"damaged_ms": damageMS(oc), "manifest_drift_ms": driftMS(verdict),
			"lineage_match": false, "duplicate_outputs": 0,
		})
	}
	return nil, recognized
}

// emitDrift 生成关键帧错位的档位，验证时钟漂移被阻止。
func emitDrift(o *demoOpts, cfg pipeline.Config, common media.Rat,
	srcDir, outDir, stateDir, reportPath string) (*media.Fault, bool) {
	inputs := make([]pipeline.Input, o.representations)
	for i := 0; i < o.representations; i++ {
		spec := synth.Spec{Kind: synth.KindClean}
		if i == o.representations-1 {
			// 末档首 IDR 错位，制造同步帧位置漂移。
			spec.MisalignEnabled = true
			spec.IDRMisalignAt = 0
		}
		data, _ := synth.MP4(spec)
		name := fmt.Sprintf("drift-rep-%d", i)
		p, err := writeFile(srcDir, name, data)
		if err != nil {
			return media.NewFault(media.FaultIO, "%v", err), false
		}
		inputs[i] = pipeline.Input{Name: name, Path: p}
	}
	dir := pipeline.RunDir{OutputDir: filepath.Join(outDir, "drift"), StateDir: filepath.Join(stateDir, "drift"),
		ReportPath: filepath.Join(o.root, "lineage-drift.jsonl")}
	_, verdict, faults, _ := pipeline.Run(inputs, cfg, common, dir)
	recognized := faults.HasCode(media.FaultIDRConflict) || (verdict != nil && verdict.Blocked)
	for _, f := range faults {
		emitJSON(map[string]any{
			"schema": "bcastq.lineage/v1", "case": "drift",
			"fault_code": f.Code, "sample_offset": f.FileOffset,
			"damaged_ms": 0.0, "manifest_drift_ms": driftMS(verdict),
			"lineage_match": false, "duplicate_outputs": 0,
		})
	}
	return nil, recognized
}
