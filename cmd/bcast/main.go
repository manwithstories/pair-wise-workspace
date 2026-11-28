// Command bcast is the terminal entry point of the broadcast preparation
// kernel. Subcommands: demo (seeded acceptance suite) and run (single
// batch). Exit codes: 0 success, 2 unacceptable media, 3 unrecoverable or
// local I/O failure.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: bcast <demo|run> [flags]")
		os.Exit(3)
	}
	var code int
	switch os.Args[1] {
	case "demo":
		code = cmdDemo(os.Args[2:])
	case "run":
		code = cmdRun(os.Args[2:])
	default:
		fmt.Fprintln(os.Stderr, "unknown subcommand:", os.Args[1])
		code = 3
	}
	os.Exit(code)
}
