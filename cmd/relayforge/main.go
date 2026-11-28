// Command relayforge is the terminal entry point. It has no graphical
// dependencies: every option is a flag and every result is printed as labelled
// key=value lines (or JSON with --json).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"relayforge/internal/runner"
	"relayforge/internal/timebase"
)

const (
	exitOK       = 0
	exitUsage    = 1
	exitMaterial = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		usage(stdout)
		return exitOK
	}
	if args[0] != "demo" {
		fmt.Fprintf(stderr, "relayforge: unknown command %q\n\n", args[0])
		usage(stderr)
		return exitUsage
	}
	opts, jsonOut, err := parseDemoFlags(args[1:], stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		fmt.Fprintf(stderr, "relayforge: %v\n", err)
		return exitUsage
	}
	// All scratch output stays under the user's home cache unless overridden.
	if opts.WorkDir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			fmt.Fprintf(stderr, "relayforge: cannot determine cache dir: %v\n", err)
			return exitUsage
		}
		opts.WorkDir = filepath.Join(cache, "relayforge", string(opts.Case))
	}
	sum, err := runner.Run(ctx, opts)
	if err != nil {
		var f *timebase.Fault
		if errors.As(err, &f) {
			fmt.Fprintf(stderr, "relayforge: %s\n", f.Error())
		} else {
			fmt.Fprintf(stderr, "relayforge: %v\n", err)
		}
		return exitUsage
	}
	if jsonOut {
		data, err := sum.JSON()
		if err != nil {
			fmt.Fprintf(stderr, "relayforge: encode summary: %v\n", err)
			return exitUsage
		}
		fmt.Fprintf(stdout, "%s\n", data)
	} else {
		printSummary(stdout, sum)
	}
	// The planned exit code is always printed so the demo is verifiable even
	// under `go run`, which collapses every non-zero status to 1.
	if sum.ExitCode != 0 {
		return sum.ExitCode
	}
	return exitOK
}

func usage(w io.Writer) {
	fmt.Fprint(w, `relayforge — 将 HLS/DASH 清单核验为可核验的分片目录

用法:
  relayforge demo --case clean   [--seed 17] [--segments 48] [--renditions 3] [--queue 4]
  relayforge demo --case corrupt [--seed 17]
  relayforge demo --case recover [--seed 17] [--losses 12] [--retries 2]

选项:
  --case       clean | corrupt | recover (默认 clean)
  --seed       样例数据种子 (默认 17)
  --segments   时段数 (默认 clean=48, corrupt=16, recover=12)
  --renditions 表示层数 (默认 clean=3)
  --queue      有界队列深度 (默认 4)
  --losses     注入的瞬时丢包次数 (默认 recover=12)
  --retries    每个分片的重试次数 (默认 2)
  --format     hls | dash 构建时间段 (默认 hls)
  --workdir    临时 bundle 目录 (默认系统缓存目录)
  --outdir     目录输出位置 (默认 <workdir>/catalog)
  --json       以 JSON 输出摘要

退出码: 0 完整产出; 2 已报告不可恢复素材缺陷; 1 参数、文件或内部错误
`)
}

func parseDemoFlags(args []string, stderr io.Writer) (runner.Options, bool, error) {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		opts    runner.Options
		jsonOut bool
	)
	fs.StringVar(&opts.Case, "case", "clean", "clean|corrupt|recover")
	fs.Int64Var(&opts.Seed, "seed", 17, "fixture seed")
	fs.IntVar(&opts.Segments, "segments", 0, "slot count (0 = case default)")
	fs.IntVar(&opts.Renditions, "renditions", 0, "rendition count (0 = case default)")
	fs.IntVar(&opts.Queue, "queue", 4, "bounded queue depth")
	fs.IntVar(&opts.Losses, "losses", 0, "injected transient losses (0 = case default)")
	fs.IntVar(&opts.Retries, "retries", 2, "retry budget per segment")
	fs.StringVar(&opts.Format, "format", "hls", "hls|dash")
	fs.StringVar(&opts.WorkDir, "workdir", "", "scratch directory")
	fs.StringVar(&opts.OutDir, "outdir", "", "catalog output directory")
	fs.BoolVar(&jsonOut, "json", false, "emit JSON summary")
	if err := fs.Parse(args); err != nil {
		return opts, false, err
	}
	if fs.NArg() > 0 {
		return opts, false, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return opts, jsonOut, nil
}

func printSummary(w io.Writer, s *runner.Summary) {
	fmt.Fprintf(w, "case=%s segments=%d aligned_groups=%d av_sync_max_ms=%.3f loss_recovery_rate=%.2f p95_ms=%.3f queue_peak=%d\n",
		s.Case, s.Segments, s.AlignedGroups, s.AVSyncMaxMs, s.LossRecoveryRate, s.P95Ms, s.QueuePeak)
	fmt.Fprintf(w, "blocked_by=%s\n", listOrNone(s.BlockedBy))
	fmt.Fprintf(w, "missing_slots=%d recovered_losses=%d/%d backpressure_ms=%.3f catalog_digest=%s\n",
		s.MissingSlots, s.RecoveredLosses, s.Losses, s.BackpressureMs, shortDigest(s.CatalogDigest))
	fmt.Fprintf(w, "idempotent_digest=%s out_dir=%s\n", shortDigest(s.SecondRunDigest), s.OutDir)
	if len(s.Injected) > 0 {
		fmt.Fprintf(w, "injected=%d\n", len(s.Injected))
		for _, f := range s.Injected {
			fmt.Fprintf(w, "  %s\n", f)
		}
	}
	if len(s.Faults) > 0 {
		fmt.Fprintf(w, "faults=%d codes=%s\n", len(s.Faults), strings.Join(s.FaultCodes, ","))
		const limit = 20
		for i, f := range s.Faults {
			if i == limit {
				fmt.Fprintf(w, "  ... %d more fault(s), see --json\n", len(s.Faults)-limit)
				break
			}
			fmt.Fprintf(w, "  %s\n", f)
		}
	}
	fmt.Fprintf(w, "exit=%d\n", s.ExitCode)
}

func listOrNone(items []string) string {
	if len(items) == 0 {
		return "-"
	}
	return strings.Join(items, ",")
}

func shortDigest(d string) string {
	if len(d) <= 16 {
		return d
	}
	return d[:16]
}
