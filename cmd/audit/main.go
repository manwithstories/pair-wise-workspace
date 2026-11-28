// Command audit is the terminal adapter for pairflow: it generates
// deterministic fixtures, runs the delivery pipeline and reports results.
package main

import (
	"flag"
	"fmt"
	"os"
)

// Exit codes are part of the contract.
const (
	exitOK          = 0
	exitInputError  = 2
	exitInterrupted = 75
)

func main() {
	os.Exit(runArgs(os.Args[1:]))
}

// runArgs dispatches a subcommand and returns its exit code. Keeping this
// separate from main lets tests drive the CLI without spawning a process.
func runArgs(args []string) int {
	if len(args) < 1 {
		usage()
		return exitInputError
	}
	switch args[0] {
	case "demo":
		return runDemo(args[1:])
	case "selftest":
		return runSelftest(args[1:])
	case "fixtures":
		return runFixtures(args[1:])
	case "help", "-h", "--help":
		usage()
		return exitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", args[0])
		usage()
		return exitInputError
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `pairflow audit - broadcast subtitle and timecode delivery

usage:
  audit demo     --out DIR --fps RATE --target-bps N --chunk N
                 [--slow-consumer-ms N] [--interrupt-after N]
                 [--resume --compare MANIFEST.JSON]
  audit selftest --work DIR
  audit fixtures --out DIR

demo exits 0 on a complete delivery, 2 on input/integrity failure and
75 when --interrupt-after stopped the run with a resumable checkpoint.
`)
}

// newFlags builds a FlagSet that reports usage errors through exit code 2.
func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}
