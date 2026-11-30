// Command mediad is the terminal entry point for the media pipeline demo.
//
// Usage:
//
//	mediad demo --seed 71 --duration 180s --tracks 4 --fault loss-burst,wrap,vfr,drift
//	mediad demo --seed 72 --fault truncated-ts,bad-vtt,missing-retransmit
//
// Exit codes: 0 metrics pass, 1 metrics fail, 2 invalid input or arguments.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mediad/internal/clock"
	"mediad/internal/fixture"
	"mediad/internal/pipeline"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr *os.File) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage())
		return pipeline.ExitInput
	}
	switch args[0] {
	case "demo":
		return runDemo(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, usage())
		return pipeline.ExitOK
	default:
		fmt.Fprintf(stderr, "mediad: unknown command %q\n\n%s\n", args[0], usage())
		return pipeline.ExitInput
	}
}

func usage() string {
	return `mediad - MPEG-TS remux, subtitle alignment and recovery demo

Usage:
  mediad demo --seed N --duration DUR --tracks N --fault LIST [--rate R] [--out DIR]

Flags:
  --seed      deterministic fixture seed (non-zero)
  --duration  capture length, e.g. 180s (default 180s)
  --tracks    media lanes before the subtitle lane (default 4)
  --fault     comma-separated faults: ` + faultList() + `
  --rate      frame rate: 24, 25, 30 or 30000/1001 (default 25)
  --out       directory that receives the run manifest
  --drift-ppm device drift for the drift fault (default 600)
  --json      suppress the human-readable header (default true)

Exit codes: 0 metrics pass, 1 metrics fail, 2 damaged input or bad arguments.`
}

func faultList() string {
	out := ""
	for i, f := range fixture.KnownFaults {
		if i > 0 {
			out += ", "
		}
		out += f
	}
	return out
}

func runDemo(args []string, stdout, stderr *os.File) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	seed := fs.Int64("seed", 71, "fixture seed")
	dur := fs.Duration("duration", 180*time.Second, "capture duration")
	tracks := fs.Int("tracks", 4, "media track count")
	faults := fs.String("fault", "", "comma-separated faults")
	rateStr := fs.String("rate", "25", "frame rate")
	outDir := fs.String("out", "", "output directory")
	driftPPM := fs.Int64("drift-ppm", 600, "device drift in ppm for the drift fault")
	jsonOnly := fs.Bool("json", true, "emit only JSON metrics")
	concurrency := fs.Int("concurrency", 4, "DAG concurrency")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "mediad: %v\n", err)
		return pipeline.ExitInput
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "mediad: unexpected arguments: %v\n", fs.Args())
		return pipeline.ExitInput
	}
	if *seed == 0 {
		fmt.Fprintln(stderr, "mediad: --seed must be non-zero")
		return pipeline.ExitInput
	}
	if *dur <= 0 {
		fmt.Fprintln(stderr, "mediad: --duration must be positive")
		return pipeline.ExitInput
	}
	if *tracks < 1 || *tracks > 12 {
		fmt.Fprintln(stderr, "mediad: --tracks must be between 1 and 12")
		return pipeline.ExitInput
	}
	rate, err := clock.ParseRate(*rateStr)
	if err != nil {
		fmt.Fprintf(stderr, "mediad: %v\n", err)
		return pipeline.ExitInput
	}
	faultSet, err := fixture.ParseFaults(*faults)
	if err != nil {
		fmt.Fprintf(stderr, "mediad: %v\n", err)
		return pipeline.ExitInput
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	cfg := pipeline.Configuration{
		Seed: *seed, Duration: *dur, Tracks: *tracks, Faults: faultSet,
		Rate: rate, OutDir: *outDir, Concurrency: *concurrency, DriftPPM: *driftPPM,
	}
	metrics, runErr := pipeline.Run(ctx, cfg)
	if !*jsonOnly {
		fmt.Fprintf(stderr, "mediad: seed=%d tracks=%d duration=%s rate=%s faults=%v\n",
			*seed, *tracks, *dur, rate, faultSet)
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(metrics); err != nil {
		fmt.Fprintf(stderr, "mediad: encoding metrics: %v\n", err)
		return pipeline.ExitInput
	}
	// Diagnostics go to stderr so stdout stays a clean JSON stream.
	if !*jsonOnly && runErr != nil {
		fmt.Fprintf(stderr, "mediad: %v\n", runErr)
	}
	// Damage diagnostics are printed whenever the run delivered a degraded
	// or rejected input, including the gap-only path where the pipeline
	// completes without a scheduler error.
	if runErr != nil || metrics.ExitCode == pipeline.ExitInput || metrics.GapCount > 0 {
		for _, e := range metrics.Errors {
			fmt.Fprintf(stderr, "mediad: fault: %s\n", e)
		}
		if metrics.GapCount > 0 {
			fmt.Fprintf(stderr, "mediad: gaps=%d first_missing_seq=%d\n", metrics.GapCount, metrics.FirstGapSeq)
		}
		if metrics.TruncatedBytes > 0 {
			fmt.Fprintf(stderr, "mediad: truncated_bytes=%d\n", metrics.TruncatedBytes)
		}
		if metrics.BlockedDependency != "" {
			fmt.Fprintf(stderr, "mediad: blocked_dependency=%s downstream=%v\n", metrics.BlockedDependency, metrics.BlockedDownstream)
		}
	}
	code := metrics.ExitCode
	if runErr != nil && code == pipeline.ExitOK {
		code = pipeline.ExitMetrics
	}
	if errors.Is(runErr, context.Canceled) {
		code = pipeline.ExitInput
	}
	return code
}
