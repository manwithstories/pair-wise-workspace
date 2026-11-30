package main

import (
	"flag"
	"fmt"
	"os"
)

func cmdDemo(args []string) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	seed := fs.Int64("seed", 42, "随机种子")
	tracks := fs.Int("tracks", 4, "字幕轨道数")
	frames := fs.Int("frames", 1200, "帧数")
	faults := fs.String("faults", "", "注入故障,逗号分隔")
	out := fs.String("out", "archive_out", "输出目录")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	faultSet, err := parseFaults(*faults)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitUsage
	}
	gen, err := generate(genSpec{dir: *out, seed: *seed,
		tracks: *tracks, frames: *frames, faults: faultSet})
	if err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		return exitError
	}
	fmt.Printf("generated_inputs=%d corruptions=%d\n", len(gen.inputs), gen.corruptions)
	fmt.Println("exit_code=0")
	return exitOK
}
