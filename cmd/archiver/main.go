// Command archiver restores long-term media archives from local
// Matroska/WebM files and impaired RTP回传 streams, with checkpointed
// resume. It is a pure terminal tool: all behaviour is driven by flags
// and all results are printed as key=value lines.
//
// Exit codes: 0 success, 2 damaged input fully reported, 1 argument or
// internal error.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"archiver/internal/pipeline"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 || args[0] != "demo" {
		fmt.Fprintln(os.Stderr, "usage: archiver demo --seed N --duration 120s --bandwidth 2Mbps --burst-loss N --checkpoint-dir DIR [--case normal|truncated-ebml]")
		return 1
	}
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	seed := fs.Int64("seed", 1, "deterministic sample seed")
	duration := fs.Duration("duration", 120*time.Second, "archive duration (e.g. 120s)")
	bandwidth := fs.String("bandwidth", "2Mbps", "回传 bandwidth (e.g. 2Mbps, 512Kbps)")
	burst := fs.Int("burst-loss", 12, "consecutive burst loss length in packets")
	caseName := fs.String("case", "normal", "sample case: normal | truncated-ebml")
	dir := fs.String("checkpoint-dir", "", "checkpoint directory (required)")
	if err := fs.Parse(args[1:]); err != nil {
		return 1
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "error: --checkpoint-dir is required")
		return 1
	}
	rep, err := pipeline.Run(pipeline.Params{
		Seed: *seed, Duration: *duration, Bandwidth: *bandwidth,
		BurstLoss: *burst, Case: *caseName, CheckpointDir: *dir,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	fmt.Printf("status=%s\n", rep.Status)
	if rep.FirstMissingOffset > 0 {
		fmt.Printf("first_missing_offset=%d\n", rep.FirstMissingOffset)
	}
	fmt.Printf("sync_error_ms=%.1f\n", rep.SyncErrorMs)
	fmt.Printf("recovery_rate=%.2f\n", rep.RecoveryRate)
	fmt.Printf("p95_latency_ms=%.1f\n", rep.P95LatencyMs)
	fmt.Printf("duplicate_packets=%d\n", rep.DuplicatePackets)
	fmt.Printf("reordered_packets=%d\n", rep.ReorderedPackets)
	fmt.Printf("burst_lost_packets=%d\n", rep.BurstLostPackets)
	fmt.Printf("unrecoverable_packets=%d\n", rep.Unrecoverable)
	fmt.Printf("ebml_blocks=%d\n", rep.EBMLBlocks)
	fmt.Printf("committed_blocks=%d\n", rep.CommittedBlocks)
	fmt.Printf("chunks=%d\n", rep.Chunks)
	fmt.Printf("checkpoint_resume=%s\n", rep.CheckpointResume)
	fmt.Printf("input_sha256=%s\n", rep.InputSHA256)
	fmt.Printf("index_sha256=%s\n", rep.IndexSHA256)
	return rep.ExitCode()
}
