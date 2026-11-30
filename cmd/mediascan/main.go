// Command mediascan is the terminal front end for the media transport
// scanner. It generates its own MP4 samples, runs the scan/stream/metadata
// pipeline and prints a stable, machine-readable report.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"mediascan/internal/fixture"
	"mediascan/internal/pipeline"
)

// Exit codes are part of the demo contract.
const (
	exitOK      = 0 // processing completed
	exitFailure = 1 // bad parameters or execution error
	exitDamaged = 2 // input damaged but diagnostics produced
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

const usageText = `mediascan — inspect MP4 transport samples for damage and A/V alignment

Usage:
  mediascan demo [flags]
  mediascan scan [flags] <file>
  mediascan help

demo flags:
  --seed int                fixture PRNG seed (default 42)
  --loss float              primary-copy loss ratio, 0..1 (default 0)
  --duplicates int          redundant copies per unit (default 1)
  --slow-consumer-ms int    per-write consumer delay (default 0)
  --buffer-bytes int        stream window ceiling (default 65536)
  --truncate-at int         cut the generated file at this byte offset
  --chunk int               bytes read per stream step (accepted, unused)
  --json                    emit the report as JSON
  --index-out path          write the digest-bound index to path
  --index-in path           validate/reuse an existing index
  --duration-seconds int    demo content length (default 60)

scan flags:
  --buffer-bytes int
  --json
`

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return exitFailure
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return exitOK
	case "demo":
		return runDemo(ctx, args[1:], stdout, stderr)
	case "scan":
		return runScan(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "mediascan: unknown command %q\n\n%s", args[0], usageText)
		return exitFailure
	}
}

// demoFlags carries every accepted demo parameter.
type demoFlags struct {
	seed           int64
	loss           float64
	duplicates     int
	slowConsumerMS int
	bufferBytes    int64
	truncateAt     int
	durationSecs   int
	reorder        float64
	largeBox       bool
	jsonOut        bool
	indexOut       string
	indexIn        string
}

func parseDemoFlags(args []string, stderr io.Writer) (demoFlags, error) {
	var f demoFlags
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Int64Var(&f.seed, "seed", 42, "fixture PRNG seed")
	fs.Float64Var(&f.loss, "loss", 0, "primary-copy loss ratio 0..1")
	fs.IntVar(&f.duplicates, "duplicates", 1, "redundant copies per unit")
	fs.Float64Var(&f.reorder, "reorder", 0, "redundant-copy reorder ratio 0..1")
	fs.IntVar(&f.slowConsumerMS, "slow-consumer-ms", 0, "per-write consumer delay")
	fs.Int64Var(&f.bufferBytes, "buffer-bytes", 65536, "stream window ceiling")
	fs.IntVar(&f.truncateAt, "truncate-at", 0, "cut the generated file at this offset")
	fs.BoolVar(&f.largeBox, "large-box", false, "inject an oversized declared box")
	fs.IntVar(&f.durationSecs, "duration-seconds", 60, "demo content length")
	fs.BoolVar(&f.jsonOut, "json", false, "emit JSON")
	fs.StringVar(&f.indexOut, "index-out", "", "write the index to this path")
	fs.StringVar(&f.indexIn, "index-in", "", "reuse the index at this path")
	var unusedChunk int
	fs.IntVar(&unusedChunk, "chunk", 0, "accepted for compatibility")
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	if fs.NArg() != 0 {
		return f, fmt.Errorf("unexpected arguments: %v", strings.Join(fs.Args(), " "))
	}
	if f.loss < 0 || f.loss > 1 {
		return f, fmt.Errorf("--loss must be in [0,1], got %v", f.loss)
	}
	if f.reorder < 0 || f.reorder > 1 {
		return f, fmt.Errorf("--reorder must be in [0,1], got %v", f.reorder)
	}
	if f.bufferBytes <= 0 {
		return f, fmt.Errorf("--buffer-bytes must be positive")
	}
	if f.duplicates < 0 {
		return f, fmt.Errorf("--duplicates must be >= 0")
	}
	if f.slowConsumerMS < 0 {
		return f, fmt.Errorf("--slow-consumer-ms must be >= 0")
	}
	return f, nil
}

func runDemo(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f, err := parseDemoFlags(args, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mediascan: %v\n", err)
		return exitFailure
	}
	data, err := fixture.Demo(fixture.DemoOptions{
		Seed: f.seed, DurationSeconds: f.durationSecs, TruncateAt: f.truncateAt,
		InjectOversized: f.largeBox,
	})
	if err != nil {
		fmt.Fprintf(stderr, "mediascan: fixture: %v\n", err)
		return exitFailure
	}

	opts := pipeline.Options{
		Seed:           f.seed,
		LossPPM:        ppm(f.loss),
		Duplicates:     f.duplicates,
		ReorderPPM:     ppm(f.reorder),
		SlowConsumerMS: f.slowConsumerMS,
		BufferBytes:    f.bufferBytes,
		WantsIndex:     f.indexOut != "",
	}
	if f.indexIn != "" {
		blob, err := os.ReadFile(f.indexIn)
		if err != nil {
			fmt.Fprintf(stderr, "mediascan: read index: %v\n", err)
			return exitFailure
		}
		opts.IndexJSON = blob
	}

	rep, err := pipeline.Run(ctx, data, opts)
	if err != nil {
		fmt.Fprintf(stderr, "mediascan: %v\n", err)
		return exitFailure
	}
	if f.indexOut != "" {
		if err := ensureIndexPath(f.indexOut); err != nil {
			fmt.Fprintf(stderr, "mediascan: prepare index dir: %v\n", err)
			return exitFailure
		}
		if err := os.WriteFile(f.indexOut, rep.IndexBlob, 0o644); err != nil {
			fmt.Fprintf(stderr, "mediascan: write index: %v\n", err)
			return exitFailure
		}
	}

	if f.jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintf(stderr, "mediascan: encode report: %v\n", err)
			return exitFailure
		}
	} else {
		printReport(stdout, rep)
	}
	return rep.ExitCode()
}

func runScan(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var buffer int64
	var jsonOut bool
	fs.Int64Var(&buffer, "buffer-bytes", 65536, "stream window ceiling")
	fs.BoolVar(&jsonOut, "json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return exitFailure
	}
	if fs.NArg() != 1 {
		fmt.Fprintf(stderr, "mediascan: scan needs exactly one file\n")
		return exitFailure
	}
	path := fs.Arg(0)
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "mediascan: read %s: %v\n", path, err)
		return exitFailure
	}
	rep, err := pipeline.Run(ctx, data, pipeline.Options{BufferBytes: buffer})
	if err != nil {
		fmt.Fprintf(stderr, "mediascan: %v\n", err)
		return exitFailure
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return exitFailure
		}
	} else {
		printReport(stdout, rep)
	}
	return rep.ExitCode()
}

// ppm converts a 0..1 ratio into integer parts per million.
func ppm(ratio float64) int {
	if ratio <= 0 {
		return 0
	}
	if ratio >= 1 {
		return 1_000_000
	}
	return int(ratio*1_000_000 + 0.5)
}

// printReport renders the human-readable summary whose keys the acceptance
// harness greps for.
func printReport(w io.Writer, rep *pipeline.Report) {
	p := func(format string, args ...any) { fmt.Fprintf(w, format+"\n", args...) }

	p("mediascan report")
	p("  input_bytes            %d", rep.InputBytes)
	p("  input_digest           %s", rep.InputDigest)
	p("  complete               %v", rep.Complete)
	if rep.TruncateOffset > 0 {
		p("  truncate_offset        %d", rep.TruncateOffset)
	}
	p("  index_reused           %s", rep.IndexReused)
	if rep.IndexState != "" {
		p("  index_state            %s", rep.IndexState)
	}
	p("")
	p("tracks")
	for _, tr := range rep.Tracks {
		p("  #%d %-4s %6d Hz  samples=%-6d sync=%-4d duration=%d", tr.ID, tr.Handler, tr.Timescale, tr.Samples, tr.Sync, tr.Duration)
	}
	p("")
	p("keyframes")
	for _, kf := range rep.Keyframes {
		p("  #%d %-4s sync=%-4d min=%d median=%d max=%d missing=%v wrap=%v zero=%d",
			kf.TrackID, kf.Handler, kf.SyncSamples, kf.MinTicks, kf.MedianTicks, kf.MaxTicks, kf.Missing, kf.Wraparound, kf.ZeroDurations)
	}
	p("")
	p("metadata")
	p("  events=%d kinds=%v", rep.Metadata.Events, rep.Metadata.ByKind)
	p("")
	p("metrics")
	p("  av_sync_p95_ms         %d", rep.Sync.P95MS)
	p("  av_sync_p50_ms         %d", rep.Sync.P50MS)
	p("  av_sync_max_ms         %d", rep.Sync.MaxMS)
	p("  av_sync_pairs          %d", rep.Sync.Pairs)
	p("  pipeline_p95_ms        %d", rep.PipelineP95MS)
	p("  pipeline_p50_ms        %d", rep.PipelineP50MS)
	p("  pipeline_max_ms        %d", rep.PipelineMaxMS)
	p("  packet_recovery_rate   %.2f%%", float64(rep.Stream.RecoveryRatePPM)/10000)
	p("  packets_read           %d", rep.Stream.PacketsRead)
	p("  packets_lost           %d", rep.Stream.PacketsLost)
	p("  packets_recovered      %d", rep.Stream.PacketsRecovered)
	p("  dropped_primary        %d", rep.Stream.DroppedPrimary)
	p("  reordered              %d", rep.Stream.Reordered)
	p("  backpressure_events    %d", rep.Stream.Backpressure)
	p("  peak_buffer_bytes      %d (limit %d)", rep.PeakBufferBytes, rep.BufferLimit)
	p("")
	p("corrupt_ranges")
	if len(rep.CorruptRanges) == 0 {
		p("  none")
	}
	for _, r := range rep.CorruptRanges {
		p("  [%d,%d)", r.Start, r.End)
	}
	p("")
	p("faults (%d)", len(rep.Faults))
	for i, f := range rep.Faults {
		if i >= 20 {
			p("  ... %d more", len(rep.Faults)-20)
			break
		}
		loc := ""
		if f.TrackID != 0 {
			loc = fmt.Sprintf(" track=%d", f.TrackID)
		}
		if f.ByteEnd > f.ByteStart {
			loc += fmt.Sprintf(" bytes=[%d,%d)", f.ByteStart, f.ByteEnd)
		}
		p("  %-14s %-5s%s %s", f.Kind, f.Severity, loc, f.Message)
	}
	if rep.TruncateOffset > 0 {
		p("")
		p("truncation detected at byte %d; see truncate_offset above", rep.TruncateOffset)
	}
}

// ensureIndexPath makes a parent directory for --index-out if needed.
func ensureIndexPath(path string) error {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	return os.MkdirAll(dir, 0o755)
}
