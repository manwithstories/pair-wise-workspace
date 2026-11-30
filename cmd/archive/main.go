// Command archive 是媒资档案恢复流水线的终端演示适配器；
// 交付主体为 internal/ 下可复用的时间线与渲染处理库。
//
// 退出码：0 验收通过；1 输入或恢复错误；2 参数错误。
package main

import (
	"fmt"
	"os"
)

const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return exitUsage
	}
	switch args[0] {
	case "demo":
		return cmdDemo(args[1:])
	case "verify":
		return cmdVerify(args[1:])
	default:
		usage()
		return exitUsage
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `用法:
  archive demo   --seed N --tracks N --frames N --faults a,b,c --resume [--out DIR]
  archive verify --seed N [--frames N] [--tracks N] [--faults a,b,c]
故障类型: drift,wrap,drop,truncated,index-stale
退出码: 0 通过, 1 输入或恢复错误, 2 参数错误`)
}
