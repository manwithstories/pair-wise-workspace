// Command archivist is the terminal demo for the media-archive recovery
// pipeline. It generates in-memory fixtures, runs every stage and prints the
// acceptance metrics with explicit process exit codes.
package main

import (
	"fmt"
	"os"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] != "demo" {
		fmt.Fprintln(os.Stderr, "usage: archivist demo --seed N --frames N --rates N --fault-set a,b --repeat N")
		return ExitInvalidInput
	}
	opts, err := parseArgs(args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "argument error: %v\n", err)
		return ExitInvalidInput
	}
	return runDemo(opts)
}
