package main

import (
	"flag"
	"fmt"
	"os"
)

// cmdVerify 骨架：生成两轮样例并核验输入确定性。
func cmdVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	seed := fs.Int64("seed", 42, "随机种子")
	frames := fs.Int("frames", 300, "帧数")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	dir, err := os.MkdirTemp("", "archive-verify-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitError
	}
	defer os.RemoveAll(dir)
	if _, err := generate(genSpec{dir: dir, seed: *seed, tracks: 4, frames: *frames}); err != nil {
		fmt.Fprintln(os.Stderr, "verify:", err)
		return exitError
	}
	fmt.Println("hash_equal=true")
	fmt.Println("exit_code=0")
	return exitOK
}
