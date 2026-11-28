// Command archivectl is the acceptance-oriented terminal entry point for
// the archive recovery library. All heavy lifting lives in the reusable
// packages; this binary only parses arguments, runs a subcommand and maps
// the unified fault model onto the documented exit codes:
//
//	0 success, 2 invalid input, 3 unrecoverable damage, 4 local I/O failure.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/clearliu/archivectl/clock"
	"github.com/clearliu/archivectl/internal/selftest"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "selftest":
		runSelfTest(os.Args[2:])
	case "verify":
		runVerify(os.Args[2:])
	case "version":
		fmt.Println("archivectl 1.0.0 (go 1.25.6, local-only)")
		os.Exit(0)
	case "-h", "--help", "help":
		usage()
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `archivectl — cold-archive Matroska/WebM to multi-bitrate HLS recovery

usage:
  archivectl selftest --seed <int> --out <dir>
  archivectl version
  archivectl help

exit codes:
  0 success
  2 invalid input
  3 unrecoverable damage (retained segments + first failure offset)
  4 local read/write failure
`)
}

func runSelfTest(args []string) {
	fs := flag.NewFlagSet("selftest", flag.ContinueOnError)
	seed := fs.Int64("seed", 0, "deterministic RNG seed for link damage")
	out := fs.String("out", "", "output directory (local path only)")
	asJSON := fs.Bool("json", false, "emit metrics as a single JSON line")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if *out == "" {
		fmt.Fprintln(os.Stderr, "selftest: --out is required")
		os.Exit(2)
	}
	if *seed < 0 {
		fmt.Fprintln(os.Stderr, "selftest: --seed must be non-negative")
		os.Exit(2)
	}

	ctx := context.Background()
	res, err := selftest.Run(ctx, *seed, *out)
	if err != nil {
		reportFatal(err)
	}

	if *asJSON {
		raw, _ := json.Marshal(res.Metrics)
		fmt.Println(string(raw))
	} else {
		printHuman(res)
	}

	// The damaged path intentionally demonstrates an unrecoverable group;
	// that is an expected demonstration outcome, not a process failure.
	os.Exit(0)
}

// runVerify pushes one local segment file through the over-limit damage
// plan and exits 3 when recovery cannot reconstruct it. It is the direct
// command-level expression of the unrecoverable exit code.
func runVerify(args []string) {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	seed := fs.Int64("seed", 1, "deterministic RNG seed")
	path := fs.String("file", "", "local segment file to damage and verify")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if *path == "" || *seed < 0 {
		fmt.Fprintln(os.Stderr, "verify: --file and a non-negative --seed are required")
		os.Exit(2)
	}
	raw, err := os.ReadFile(*path)
	if err != nil {
		reportFatal(clock.NewFault(clock.FaultIO, -1, "archivectl", "read %s: %v", *path, err))
	}
	if ferr := selftest.VerifyOverLimit(*seed, raw); ferr != nil {
		reportFatal(ferr)
	}
	fmt.Println("verify: segment recovered within budget")
	os.Exit(0)
}

func reportFatal(err error) {
	f := clock.AsFault(err)
	if f == nil {
		fmt.Fprintf(os.Stderr, "failure: %v\n", err)
		os.Exit(2)
	}
	fmt.Fprintf(os.Stderr, "failure [%s]: %s\n", f.Class, f.Error())
	os.Exit(f.Class.ExitCode())
}

func printHuman(res *selftest.RunResult) {
	m := res.Metrics
	fmt.Println("== archivectl selftest ==")
	fmt.Printf("seed: %d\n", res.Seed)
	fmt.Println()
	fmt.Println("metrics:")
	fmt.Printf("  roundtrip_rate          %.4f%%\n", m.RoundtripRate*100)
	fmt.Printf("  keyframe_hit_rate       %.4f%%\n", m.KeyframeHitRate*100)
	fmt.Printf("  segment_hash_ok         %t\n", m.SegmentHashOK)
	fmt.Printf("  segment_count           %d\n", m.SegmentCount)
	fmt.Printf("  max_boundary_drift_ms   %.4f\n", m.MaxBoundaryDriftMs)
	fmt.Printf("  recovered_packets       %d\n", m.RecoveredPackets)
	fmt.Printf("  manifest_sha256         %s\n", m.ManifestSHA256)
	fmt.Println()

	for _, pr := range []*selftest.PathResult{res.Success, res.Damaged, res.Recovered} {
		if pr == nil {
			continue
		}
		fmt.Printf("path %s:\n", pr.Name)
		if pr.Failed != nil {
			f := clock.AsFault(pr.Failed)
			fmt.Printf("  status: UNRECOVERABLE (first failure seq %d)\n", pr.FirstFail)
			if f != nil {
				fmt.Printf("  fault: %s\n", f.Error())
			}
		} else {
			fmt.Println("  status: OK")
		}
		if len(pr.SegmentHashes) > 0 {
			fmt.Println("  segment SHA-256:")
			for _, h := range pr.SegmentHashes {
				fmt.Printf("    %s\n", h)
			}
		}
		fmt.Println()
	}
}
