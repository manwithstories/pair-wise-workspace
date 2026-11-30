package main

import (
	"flag"
	"fmt"
	"os"
)

// cmdVerify 重复执行同一确定性流水线，核验帧哈希一致。
func cmdVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	seed := fs.Int64("seed", 42, "随机种子")
	tracks := fs.Int("tracks", 4, "字幕轨道数")
	frames := fs.Int("frames", 300, "帧数")
	faults := fs.String("faults", "drift,wrap,drop,truncated", "注入故障,逗号分隔")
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
	var hashes []string
	for run := 0; run < 2; run++ {
		dir, err := os.MkdirTemp("", "archive-verify-*")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return exitError
		}
		defer os.RemoveAll(dir)
		res, err := runPipeline(pipeConfig{
			dir: dir, seed: *seed, tracks: *tracks, frames: *frames,
			faults: faultSet, resume: true, writeFrames: false,
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "verify:", err)
			return exitError
		}
		hashes = append(hashes, res.manifestHash)
	}
	equal := hashes[0] == hashes[1]
	fmt.Printf("frames=%d\n", *frames)
	fmt.Printf("hash_equal=%t\n", equal)
	fmt.Println("manifest_hash=" + hashes[0])
	code := exitOK
	if !equal {
		code = exitError
	}
	fmt.Printf("exit_code=%d\n", code)
	return code
}
