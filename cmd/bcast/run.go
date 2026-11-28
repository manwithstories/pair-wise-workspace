package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"bcast/internal/dag"
	"bcast/internal/fault"
	"bcast/internal/fixture"
)

// cmdRun executes a single batch against a pre-generated fixture set.
func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	seed := fs.Int64("seed", 42, "fixture seed")
	faults := fs.String("faults", "", "comma-separated fixture faults")
	cache := fs.String("retry-cache", filepath.Join(os.TempDir(), "bcast-cache"), "retry cache dir")
	out := fs.String("out", filepath.Join(os.TempDir(), "bcast-out"), "output dir")
	failMux := fs.Bool("fail-mux", false, "inject a persistent mux failure (test hook)")
	audioCodec := fs.String("audio-codec", "aac", "fixture audio codec: aac or mp3")
	if err := fs.Parse(args); err != nil {
		return 3
	}
	fx, err := fixture.Generate(fixture.Options{
		Seed: *seed, Dir: filepath.Join(*out, "fixture"), Faults: splitCSV(*faults),
		AudioCodec: *audioCodec,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "fixture:", err)
		return 3
	}
	rep, err := runBatch(context.Background(), fx, pipelineOpts{
		workDir:    filepath.Join(*out, "work"),
		outDir:     *out,
		cacheDir:   *cache,
		fixture:    fx,
		targetKbps: 1600,
		failMux:    *failMux,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "run:", err)
		return exitCode(err)
	}
	printReport("run", rep)
	return 0
}

// runBatch executes the DAG for one case and returns the scheduler report.
func runBatch(ctx context.Context, fx *fixture.Result, o pipelineOpts) (*dag.Report, error) {
	for _, d := range []string{o.workDir, o.outDir, o.cacheDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fault.Wrap(fault.KindIO, "dag", err, "mkdir "+d)
		}
	}
	j, err := dag.OpenJournal(o.cacheDir)
	if err != nil {
		return nil, err
	}
	s, err := buildPipeline(o, j)
	if err != nil {
		return nil, err
	}
	rep := s.Run(ctx)
	if rep.Err != nil {
		return rep, rep.Err
	}
	return rep, nil
}

// exitCode maps a failure to the process exit code contract.
func exitCode(err error) int {
	switch fault.KindOf(err) {
	case fault.KindUnknownCodec, fault.KindNonMonotonicPTS,
		fault.KindManifestMismatch, fault.KindClipping, fault.KindCorrupt:
		return 2 // unacceptable media
	default:
		return 3 // unrecoverable or local I/O
	}
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	return out
}

func printReport(prefix string, rep *dag.Report) {
	total := 0
	for _, a := range rep.Attempts {
		total += a
	}
	fmt.Printf("%s completed=%d skipped=%d blocked=%v first_blocked=%s attempts=%d duplicates=%d\n",
		prefix, len(rep.Completed), len(rep.Skipped), rep.Blocked, rep.FirstBlocked, total, rep.Duplicates)
}
