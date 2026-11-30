package main

import (
	"flag"
	"fmt"
	"os"

	"archive/internal/timeline"
)

func cmdDemo(args []string) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	seed := fs.Int64("seed", 42, "随机种子")
	tracks := fs.Int("tracks", 4, "字幕轨道数")
	frames := fs.Int("frames", 1200, "帧数")
	faults := fs.String("faults", "", "注入故障,逗号分隔")
	resume := fs.Bool("resume", false, "模拟中断并续跑")
	out := fs.String("out", "archive_out", "输出目录")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	faultSet, err := parseFaults(*faults)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitUsage
	}
	if *tracks < 1 || *tracks > 64 || *frames < 1 || *frames > 1_000_000 {
		fmt.Fprintln(os.Stderr, "参数超限: tracks 1..64, frames 1..1000000")
		return exitUsage
	}
	res, err := runPipeline(pipeConfig{
		dir: *out, seed: *seed, tracks: *tracks, frames: *frames,
		faults: faultSet, resume: *resume, writeFrames: true,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		return exitError
	}
	printIssues(res.issues)
	fmt.Println(res.report.String())
	fmt.Println("manifest_hash=" + res.manifestHash)
	code := exitOK
	if !acceptOK(res, *frames) {
		code = exitError
	}
	fmt.Printf("exit_code=%d\n", code)
	return code
}

// acceptOK 按验收阈值核验：同步误差≤20ms、恢复率≥0.95、帧数齐、无失败帧。
func acceptOK(res pipeResult, frames int) bool {
	r := res.report
	return r.SyncErrorMs <= 20 &&
		r.PacketRecoveryRate >= 0.95 &&
		r.Frames == int64(frames) &&
		r.Failures == 0 &&
		r.ResumeHashEqual
}

func printIssues(issues []timeline.Issue) {
	const limit = 20
	for i, is := range issues {
		if i >= limit {
			fmt.Printf("issue ... 其余 %d 条省略\n", len(issues)-limit)
			break
		}
		fmt.Println("issue " + is.String())
	}
}
