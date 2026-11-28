// Command relay is the terminal entry point for the edge-node frame
// pipeline. It runs entirely locally with no network or audio support and
// exposes three subcommands:
//
//	relay demo   generate fixtures, inject faults and an interruption,
//	             resume, and print the acceptance key=value report
//	relay run    run (or resume) a pipeline over an existing work dir
//	relay verify re-validate a manifest directory and report bad cases
//
// Exit codes: 0 success, 2 bad arguments, 3 unrecoverable input error,
// 75 the internally interrupted child process (the parent resumes and
// still exits 0).
package main

import (
	"fmt"
	"os"
	"strconv"
)

const (
	exitOK        = 0
	exitArgs      = 2
	exitInput     = 3
	exitInterrupt = 75
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(exitArgs)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "demo":
		err = runDemo(args)
	case "run":
		err = runCommand(args)
	case "verify":
		err = verifyCommand(args)
	case "-h", "--help", "help":
		usage()
		os.Exit(exitOK)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", cmd)
		usage()
		os.Exit(exitArgs)
	}
	if err != nil {
		handleErr(err)
	}
}

func handleErr(err error) {
	if err == errInterrupted {
		fmt.Fprintln(os.Stderr, "interrupted at checkpoint boundary; resume with the same command")
		os.Exit(exitInterrupt)
	}
	if ce, ok := asClockError(err); ok && hardFault(ce) {
		fmt.Fprintf(os.Stderr, "unrecoverable input error: %v\n", err)
		os.Exit(exitInput)
	}
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	os.Exit(exitInput)
}

func usage() {
	fmt.Fprint(os.Stderr, `relay — edge-node PNG frame pipeline

usage:
  relay demo   --seed N --tracks N --frames N --interrupt-after N
               --inject all|truncation|crc|digest|cache|none --work DIR
  relay run    --work DIR [--total N]
  relay verify --work DIR

exit codes: 0 ok, 2 bad arguments, 3 unrecoverable input, 75 interrupted child
`)
}

// flags is a minimal positional-flag parser (no external dependency).
type flags struct {
	values map[string]string
}

func parseFlags(args []string, required []string) (*flags, error) {
	f := &flags{values: map[string]string{}}
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if len(tok) < 3 || tok[:2] != "--" {
			return nil, fmt.Errorf("expected --flag, got %q", tok)
		}
		key := tok[2:]
		if i+1 >= len(args) {
			return nil, fmt.Errorf("flag --%s needs a value", key)
		}
		f.values[key] = args[i+1]
		i++
	}
	for _, r := range required {
		if _, ok := f.values[r]; !ok {
			return nil, fmt.Errorf("missing required flag --%s", r)
		}
	}
	return f, nil
}

func (f *flags) intOr(key string, def int64) (int64, error) {
	v, ok := f.values[key]
	if !ok {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("--%s must be a non-negative integer, got %q", key, v)
	}
	return n, nil
}

func (f *flags) stringOr(key, def string) string {
	if v, ok := f.values[key]; ok {
		return v
	}
	return def
}
