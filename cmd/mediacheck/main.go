// Command mediacheck is a local-only HLS/DASH segment inspector. It generates
// synthetic fixtures, scans manifests into a resumable index, streams segment
// execution with bounded concurrency and verifies output checksums.
//
// Exit codes: 0 = completed and verified; 2 = media damage found but the
// report itself is complete; 1 = command or input could not be processed.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"pairflow/internal/fixture"
	"pairflow/internal/index"
	"pairflow/internal/manifest"
	"pairflow/internal/model"
	"pairflow/internal/report"
	"pairflow/internal/runner"
)

const (
	exitOK      = 0
	exitUsage   = 1
	exitDamage  = 2
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(exitUsage)
	}
	os.Exit(dispatch(os.Args[1], os.Args[2:]))
}

func dispatch(cmd string, args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "generate":
		return runGenerate(args)
	case "scan":
		return runScan(ctx, args)
	case "run":
		return runRun(ctx, args)
	case "verify":
		return runVerify(args)
	case "-h", "--help", "help":
		usage()
		return exitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", cmd)
		usage()
		return exitUsage
	}
}

func runGenerate(args []string) int {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	dir := fs.String("dir", "", "output directory for fixture trees")
	casesFlag := fs.String("cases", strings.Join(fixture.AllCases, ","), "comma-separated case names")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "generate requires --dir")
		return exitUsage
	}
	cases := strings.Split(*casesFlag, ",")
	for _, name := range cases {
		name = strings.TrimSpace(name)
		spec, err := fixture.SpecFor(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "generate: %v\n", err)
			return exitUsage
		}
		path, err := fixture.Generate(*dir, spec)
		if err != nil {
			fmt.Fprintf(os.Stderr, "generate %s: %v\n", name, err)
			return exitUsage
		}
		fmt.Printf("generated hls:%s -> %s\n", name, path)
		dashPath, err := fixture.GenerateDASH(*dir, spec)
		if err != nil {
			fmt.Fprintf(os.Stderr, "generate %s dash: %v\n", name, err)
			return exitUsage
		}
		fmt.Printf("generated dash:%s -> %s\n", name, dashPath)
	}
	return exitOK
}

func runScan(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	input := fs.String("input", "", "path to HLS playlist or DASH MPD")
	indexPath := fs.String("index", "", "path to write the scan index JSON")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *input == "" || *indexPath == "" {
		fmt.Fprintln(os.Stderr, "scan requires --input and --index")
		return exitUsage
	}
	m, parseIssues, err := parseInput(*input)
	if err != nil {
		fmt.Fprintf(os.Stderr, "scan: %v\n", err)
		return exitUsage
	}
	res, err := runner.Scan(ctx, m, *indexPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "scan: %v\n", err)
		return exitUsage
	}
	// Manifest-level issues (missing/escape) are folded into the index too.
	res.Index.Issues = append(parseIssues, res.Index.Issues...)
	if err := res.Index.Save(*indexPath); err != nil {
		fmt.Fprintf(os.Stderr, "scan: save index: %v\n", err)
		return exitUsage
	}
	printScanSummary(res)
	if hasDamage(res.Index) {
		return exitDamage
	}
	return exitOK
}

func runRun(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	indexPath := fs.String("index", "", "path to the scan index JSON")
	outDir := fs.String("out", "", "output directory for segment files")
	stopAfter := fs.Int("stop-after", 0, "stop after N newly processed segments (0 = all)")
	workers := fs.Int("workers", runner.MaxWorkers, "bounded worker pool size")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *indexPath == "" || *outDir == "" {
		fmt.Fprintln(os.Stderr, "run requires --index and --out")
		return exitUsage
	}
	idx, err := index.Load(*indexPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "run: load index: %v\n", err)
		return exitUsage
	}
	res, err := runner.Run(ctx, idx, runner.RunConfig{
		Workers:    *workers,
		StopAfter:  *stopAfter,
		OutDir:     *outDir,
		IndexPath:  *indexPath,
	})
	if err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "run: %v\n", err)
		return exitUsage
	}
	fmt.Printf("processed=%d skipped=%d failed=%d resume_ms=%d report=%s\n",
		res.Processed, res.Skipped, res.Failed, res.ResumeMillis, res.ReportPath)
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "run: cancelled; partial progress saved")
		return exitUsage
	}
	if res.Failed > 0 {
		return exitDamage
	}
	return exitOK
}

func runVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	indexPath := fs.String("index", "", "path to the scan index JSON")
	outDir := fs.String("out", "", "output directory holding segment files")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *indexPath == "" || *outDir == "" {
		fmt.Fprintln(os.Stderr, "verify requires --index and --out")
		return exitUsage
	}
	idx, err := index.Load(*indexPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify: load index: %v\n", err)
		return exitUsage
	}
	res, err := report.Verify(idx, *outDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify: %v\n", err)
		return exitUsage
	}
	printVerifySummary(idx, res)
	if !res.Consistent {
		return exitUsage
	}
	if res.SegmentsBad > 0 {
		return exitDamage
	}
	return exitOK
}

func parseInput(path string) (*manifest.Manifest, []model.Issue, error) {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".m3u8", ".m3u":
		return manifest.ParseHLS(path)
	case ".mpd":
		return manifest.ParseDASH(path)
	default:
		return nil, nil, fmt.Errorf("unsupported manifest extension %q (use .m3u8 or .mpd)", ext)
	}
}

func hasDamage(idx *index.Index) bool {
	for i := range idx.Segments {
		if len(idx.Segments[i].Issues) > 0 {
			return true
		}
	}
	return len(idx.Issues) > 0
}

func printScanSummary(res *runner.ScanResult) {
	bad := 0
	for i := range res.Index.Segments {
		if len(res.Index.Segments[i].Issues) > 0 {
			bad++
		}
	}
	firstBad := "none"
	if res.FirstBad != nil {
		firstBad = fmt.Sprintf("%s#%d@%d(%s)",
			res.FirstBad.SegmentURI, res.FirstBad.PacketIndex,
			res.FirstBad.PacketOffset, res.FirstBad.Class)
	}
	fmt.Printf("segments=%d bad_segments=%d first_bad_packet=%s keyframe_gap_ms_p95=%d drift_ppm=%d\n",
		len(res.Index.Segments), bad, firstBad, res.KeyframeP95Ms, res.DriftPPM)
}

func printVerifySummary(idx *index.Index, res *report.VerifyResult) {
	firstBad := "none"
	if res.FirstBad != nil {
		firstBad = fmt.Sprintf("%s#%d@%d(%s)",
			res.FirstBad.SegmentURI, res.FirstBad.PacketIndex,
			res.FirstBad.PacketOffset, res.FirstBad.Class)
	}
	fmt.Printf("segments=%d bad_segments=%d first_bad_packet=%s sha256=%s complete=%t consistent=%t\n",
		res.SegmentsTotal, res.SegmentsBad, firstBad, res.Checksum.Segments,
		res.Complete, res.Consistent)
}

func usage() {
	fmt.Fprintln(os.Stderr, `mediacheck - local HLS/DASH segment inspector

usage:
  mediacheck generate --dir DIR [--cases a,b,...]
  mediacheck scan     --input MANIFEST --index INDEX.json
  mediacheck run      --index INDEX.json --out DIR [--stop-after N] [--workers N]
  mediacheck verify   --index INDEX.json --out DIR

exit codes: 0 ok/verified, 2 media damage (report complete), 1 usage/input error`)
}
