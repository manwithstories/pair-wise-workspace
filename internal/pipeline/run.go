package pipeline

import (
	"os"
	"path/filepath"
	"sync"

	"bcastq/internal/clock"
	"bcastq/internal/media"
	"bcastq/internal/remux"
	"bcastq/internal/report"
	"bcastq/internal/resume"
)

// RunDir 聚合一次批次运行的目录与运行期开关。
type RunDir struct {
	Root        string
	OutputDir   string
	StateDir    string
	ReportPath  string
	Interrupt   Interrupt // 模拟写入中断的钩子
}

// Interrupt 控制模拟中断：在指定档位的检查点落盘后中断（退出 75）。
type Interrupt struct {
	Enabled    bool
	RepName    string
	Triggered  bool
	mu         sync.Mutex
}

// MarkAndCheck 由再封装流程在检查点提交后调用；命中目标档位则置位。
func (it *Interrupt) MarkAndCheck(name string) bool {
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.Enabled && name == it.RepName && !it.Triggered {
		it.Triggered = true
		return true
	}
	return false
}

// Run 执行完整批次：并发分析多档 → 时钟汇合 → 再封装 → 溯源。
// 返回每档结果、时钟裁决与聚合故障；中断命中时 interrupted=true。
func Run(inputs []Input, cfg Config, common media.Rat, dir RunDir) (outcomes []*RepOutcome, verdict *clock.Verdict, allFaults media.Faults, interrupted bool) {
	outcomes = make([]*RepOutcome, len(inputs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, cfg.Concurrency)
	var faultMu sync.Mutex
	for i, in := range inputs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, in Input) {
			defer wg.Done()
			defer func() { <-sem }()
			o, fs := AnalyzeOne(in.Path, common, cfg.LengthSize, cfg.Limits)
			if o == nil {
				o = &RepOutcome{Name: in.Name, Common: common}
			}
			o.Name = in.Name
			o.TargetBPS = in.TargetBPS
			outcomes[i] = o
			faultMu.Lock()
			allFaults = append(allFaults, fs...)
			faultMu.Unlock()
		}(i, in)
	}
	wg.Wait()

	// 共享时钟汇合（即使部分档损坏也计算漂移，裁决单独给出）。
	verdict, driftFaults := FanIn(outcomes, common, cfg.MaxDriftTick)
	allFaults = append(allFaults, driftFaults...)

	journal := resume.New(dir.StateDir)
	rj, rerr := report.NewJournal(dir.ReportPath)
	if rerr != nil {
		allFaults = append(allFaults, rerr.(*media.Fault))
		return outcomes, verdict, allFaults, false
	}
	defer rj.Close()

	cfgHash, _ := resume.ConfigHash(cfg)
	for _, o := range outcomes {
		line := emitRepReport(rj, journal, o, cfgHash, dir, &interrupted, verdict)
		_ = line
	}
	return outcomes, verdict, allFaults, interrupted
}

// emitRepReport 处理单档的再封装/复用/拒绝，并写一行溯源。
func emitRepReport(rj *report.Journal, journal *resume.Journal, o *RepOutcome,
	cfgHash string, dir RunDir, interrupted *bool, verdict *clock.Verdict) report.Line {
	line := report.Line{
		Case: o.Name, RepName: o.Name, SourceHash: o.SourceHash,
		Verdict: "ACCEPT", LineageMatch: true,
	}
	if verdict != nil {
		line.DriftMS = verdict.DriftMillis
	}
	if o.Ladder != nil {
		line.Keyframes = o.Ladder.GOP.KeyframeCount
		line.GopMaxMS = o.Ladder.GOP.GopMaxMillis
		line.DamagedMS = o.Ladder.GOP.DamagedMillis
	}
	code, off := report.FirstFault(o.Faults)
	line.FaultCode = code
	line.FaultCodes = o.Faults.Codes()
	line.SampleOffset = off
	if len(o.Faults) > 0 {
		line.Verdict = "REJECT"
		line.LineageMatch = false
	}
	// 损坏素材不生成可交付清单：直接记录并返回。
	if line.Verdict == "REJECT" {
		_ = rj.Emit(line)
		return line
	}
	// 检查点复用判定。
	cps, _ := journal.Load()
	if cp := cps[o.Name]; resume.Reusable(cp, o.SourceHash, cfgHash) {
		line.OutputHash = cp.OutputHash
		line.ResumedReps = []string{o.Name}
		line = fillBitrate(o, line)
		_ = rj.Emit(line)
		return line
	}
	// 再封装到临时文件，校验通过后原子提交。
	outPath := filepath.Join(dir.OutputDir, o.Name+".mp4")
	tmpPath := filepath.Join(dir.OutputDir, "."+o.Name+".tmp.mp4")
	if f := remuxOne(o, tmpPath, outPath, journal, cfgHash); f != nil {
		line.FaultCode = f.Code
		line.FaultCodes = []string{f.Code}
		line.SampleOffset = f.FileOffset
		line.Verdict = "REJECT"
		line.LineageMatch = false
		_ = rj.Emit(line)
		return line
	}
	cps2, _ := journal.Load()
	line.OutputHash = cps2[o.Name].OutputHash
	line = fillBitrate(o, line)
	_ = rj.Emit(line)
	if dir.Interrupt.MarkAndCheck(o.Name) {
		*interrupted = true
	}
	return line
}

// remuxOne 执行单档再封装、输出校验与检查点原子提交。
func remuxOne(o *RepOutcome, tmpPath, outPath string, journal *resume.Journal, cfgHash string) *media.Fault {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return media.NewFault(media.FaultIO, "mkdir output: %v", err)
	}
	src, err := os.Open(o.ResultPath())
	if err != nil {
		return media.NewFault(media.FaultIO, "open source: %v", err)
	}
	defer src.Close()
	tmp, err := os.OpenFile(tmpPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return media.NewFault(media.FaultIO, "open tmp: %v", err)
	}
	if faults := remux.Remux(src, tmp, o.Result); len(faults) > 0 {
		tmp.Close()
		return faults[0]
	}
	tmp.Close()
	outputHash, f := hashFile(tmpPath)
	if f != nil {
		return f
	}
	cp := &resume.Checkpoint{
		Version: resume.JournalVersion, RepName: o.Name,
		SourceHash: o.SourceHash, ConfigHash: cfgHash,
		Committed:  []resume.Range{{Start: 0, End: o.Track.SampleCount}},
		OutputPath: outPath, OutputHash: outputHash, Complete: true,
	}
	verify := func(path string) error {
		h, err := hashFile(path)
		if err != nil {
			return err
		}
		if h != outputHash {
			return media.NewFault(media.FaultOutputVerify, "output hash changed during commit")
		}
		return nil
	}
	if err := journal.Commit(cp, tmpPath, verify); err != nil {
		if mf, ok := err.(*media.Fault); ok {
			return mf
		}
		return media.NewFault(media.FaultIO, "commit: %v", err)
	}
	return nil
}

func fillBitrate(o *RepOutcome, line report.Line) report.Line {
	if o.TargetBPS > 0 {
		line.TargetBPS = o.TargetBPS
		line.ActualBPS = o.ActualBPS
		line.DeviationPct = o.Deviation
	}
	return line
}
