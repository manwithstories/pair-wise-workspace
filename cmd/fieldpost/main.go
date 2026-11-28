// fieldpost is a terminal-only command adapter for the post-capture delivery
// pipeline. Subcommands:
//
//	demo   — generate a synthetic multi-track capture and deliver it
//	resume — verify the WAL of an interrupted run and finish delivery
//
// Exit codes: 0 delivered (complete or recoverable prefix), 2 invalid
// arguments, 3 media cannot continue (existing commit preserved), 4 WAL or
// commit verification failed, 75 simulated crash point.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	exitOK          = 0
	exitInvalidArgs = 2
	exitMediaHalt   = 3
	exitVerifyFail  = 4
	exitCrash       = 75
)

// phases in pipeline order; --crash-after takes one of these names.
var phaseNames = []string{"ingest", "restore", "sync", "ledger", "quality"}

type config struct {
	seed         int64
	caseName     string
	dropStart    int
	dropLen      int
	flipCRC      int
	truncateTail int
	indexTail    int
	targetBPS    float64
	out          string
	crashAfter   string
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return exitInvalidArgs
	}
	switch args[0] {
	case "demo":
		return runDemo(args[1:])
	case "resume":
		return runResume(args[1:])
	default:
		usage()
		return exitInvalidArgs
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `usage:
  fieldpost demo   --seed N --case clean|damaged|crash [damage flags] [--target-bps N] [--out DIR] [--crash-after PHASE]
  fieldpost resume --out DIR
phases: %s
`, strings.Join(phaseNames, ", "))
}

func runDemo(args []string) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	var cfg config
	var dropBurst string
	fs.Int64Var(&cfg.seed, "seed", 1, "deterministic sample seed")
	fs.StringVar(&cfg.caseName, "case", "", "clean|damaged|crash")
	fs.StringVar(&dropBurst, "drop-burst", "", "drop N consecutive video packets from index S, as S:N")
	fs.IntVar(&cfg.flipCRC, "flip-crc", -1, "corrupt the CRC of capture record N")
	fs.IntVar(&cfg.truncateTail, "truncate-tail", 0, "cut N bytes off the capture tail")
	fs.IntVar(&cfg.indexTail, "index-tail", 0, "cut N bytes off the index tail")
	fs.Float64Var(&cfg.targetBPS, "target-bps", 2_400_000, "target delivery bitrate")
	fs.StringVar(&cfg.out, "out", filepath.Join(os.TempDir(), "fieldpost-demo"), "output directory")
	fs.StringVar(&cfg.crashAfter, "crash-after", "", "simulate a crash after this phase")
	if err := fs.Parse(args); err != nil {
		return exitInvalidArgs
	}
	if dropBurst != "" {
		s, n, err := parsePair(dropBurst)
		if err != nil {
			fmt.Fprintf(os.Stderr, "invalid --drop-burst: %v\n", err)
			return exitInvalidArgs
		}
		cfg.dropStart, cfg.dropLen = s, n
	}
	if code := validate(&cfg); code != exitOK {
		return code
	}
	return deliver(&cfg)
}

func runResume(args []string) int {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	var out string
	fs.StringVar(&out, "out", "", "output directory of an interrupted demo run")
	if err := fs.Parse(args); err != nil {
		return exitInvalidArgs
	}
	if out == "" || strings.Contains(out, "..") {
		fmt.Fprintf(os.Stderr, "resume: --out is required and must not escape\n")
		return exitInvalidArgs
	}
	return resume(out)
}

func validate(cfg *config) int {
	switch cfg.caseName {
	case "clean", "damaged", "crash":
	default:
		fmt.Fprintf(os.Stderr, "invalid --case %q\n", cfg.caseName)
		return exitInvalidArgs
	}
	if cfg.targetBPS <= 0 {
		fmt.Fprintf(os.Stderr, "invalid --target-bps\n")
		return exitInvalidArgs
	}
	if cfg.flipCRC < -1 || cfg.truncateTail < 0 || cfg.indexTail < 0 {
		fmt.Fprintf(os.Stderr, "negative damage argument\n")
		return exitInvalidArgs
	}
	if strings.Contains(cfg.out, "..") {
		fmt.Fprintf(os.Stderr, "refusing path escape in --out\n")
		return exitInvalidArgs
	}
	if cfg.crashAfter != "" {
		if cfg.caseName != "crash" {
			fmt.Fprintf(os.Stderr, "--crash-after requires --case crash\n")
			return exitInvalidArgs
		}
		ok := false
		for _, p := range phaseNames {
			if p == cfg.crashAfter {
				ok = true
			}
		}
		if !ok {
			fmt.Fprintf(os.Stderr, "unknown phase %q\n", cfg.crashAfter)
			return exitInvalidArgs
		}
	}
	return exitOK
}

func parsePair(s string) (int, int, error) {
	a, b, ok := strings.Cut(s, ":")
	if !ok {
		return 0, 0, fmt.Errorf("want S:N, got %q", s)
	}
	start, err := strconv.Atoi(a)
	if err != nil {
		return 0, 0, err
	}
	n, err := strconv.Atoi(b)
	if err != nil {
		return 0, 0, err
	}
	if start < 0 || n < 0 {
		return 0, 0, fmt.Errorf("negative value in %q", s)
	}
	return start, n, nil
}
