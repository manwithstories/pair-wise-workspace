// Command bcastq 是区域电视台母版质检与再封装的终端入口。
// 子命令：
//
//	demo  生成合成素材并跑通 clean/truncated/nal/drift/interrupt 全场景
//	run   对单个素材执行质检与再封装（损坏退出 2）
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"bcastq/internal/isobmff"
	"bcastq/internal/media"
	"bcastq/internal/pipeline"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(media.ExitGeneralError)
	}
	var code int
	switch os.Args[1] {
	case "demo":
		code = runDemo(os.Args[2:])
	case "run":
		code = runSingle(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		code = media.ExitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", os.Args[1])
		usage()
		code = media.ExitGeneralError
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprint(os.Stderr, `bcastq - broadcast master QC & remux

usage:
  bcastq demo --root DIR --representations N --cases clean,truncated,nal,drift,interrupt [--retry]
  bcastq run  --input FILE --root DIR [--target-bps N]
`)
}

func baseConfig() pipeline.Config {
	return pipeline.Config{
		MaxDriftTick: 20, // 公共时基 1000 ticks/秒 => 20ms
		Concurrency:  4,
		LengthSize:   4,
		Limits:       isobmff.DefaultLimits,
		Targets:      map[string]int64{},
	}
}

func commonTimebase() media.Rat { return media.Rat{Num: 1000, Den: 1} }

// writeFile 把合成字节落盘并返回路径。
func writeFile(dir, name string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, name+".mp4")
	return p, os.WriteFile(p, data, 0o644)
}
