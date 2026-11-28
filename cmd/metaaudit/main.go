// Command metaaudit is the terminal acceptance adapter for the broadcast
// metadata audit pipeline.
//
// Subcommands:
//
//	demo    generate a self-contained faulty HLS package and run an
//	        interruptible audit;
//	resume  continue an interrupted run from its per-variant journal;
//	verify  republish deterministically and confirm checksum stability.
//
// Exit codes: 0 success, 2 argument or unrecoverable input error,
// 3 boundary-skew or checksum mismatch.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"metaaudit/internal/fixture"
	"metaaudit/internal/pipeline"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return pipeline.ExitArgs
	}
	var err error
	switch args[0] {
	case "demo":
		err = cmdDemo(args[1:])
	case "resume":
		err = cmdResume(args[1:])
	case "verify":
		err = cmdVerify(args[1:])
	case "-h", "--help", "help":
		usage()
		return pipeline.ExitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", args[0])
		usage()
		return pipeline.ExitArgs
	}
	if err == nil {
		return pipeline.ExitOK
	}
	if pipeline.IsBlocking(err) {
		fmt.Fprintf(os.Stderr, "blocking failure: %v\n", err)
		return pipeline.ExitBoundaryOrHash
	}
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	return pipeline.ExitArgs
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  metaaudit demo   --root DIR [--variants N] [--faults a,b,c] [--interrupt-after N]
  metaaudit resume --root DIR
  metaaudit verify --root DIR [--repeat N]
`)
}

type commonFlags struct {
	root string
}

func cmdDemo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	root := fs.String("root", "", "run root directory")
	variants := fs.Int("variants", 2, "number of renditions (>=2)")
	faultsArg := fs.String("faults", "", "comma list: tail,crc,index-gap,pts-reset")
	interrupt := fs.Int("interrupt-after", 0, "stop after N segments (0 = run to completion)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *root == "" {
		return fmt.Errorf("--root is required")
	}
	faults := map[string]bool{}
	for _, name := range strings.Split(*faultsArg, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		switch name {
		case fixture.FaultTail, fixture.FaultCRC, fixture.FaultIndexGap, fixture.FaultPTSReset:
			faults[name] = true
		default:
			return fmt.Errorf("unknown fault %q", name)
		}
	}
	if err := fixture.Generate(fixture.Spec{
		Root: *root, Variants: *variants, Segments: 6, Faults: faults,
	}); err != nil {
		return err
	}
	sum, err := pipeline.Run(context.Background(), pipeline.Options{
		Root: *root, ClockRate: 90000, InterruptAfter: *interrupt,
	})
	printSummary(sum)
	return err
}

func cmdResume(args []string) error {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	root := fs.String("root", "", "run root directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *root == "" {
		return fmt.Errorf("--root is required")
	}
	sum, err := pipeline.Run(context.Background(), pipeline.Options{
		Root: *root, ClockRate: 90000, Resume: true,
	})
	printSummary(sum)
	return err
}

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	root := fs.String("root", "", "run root directory")
	repeat := fs.Int("repeat", 1, "number of full republish runs to compare")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *root == "" {
		return fmt.Errorf("--root is required")
	}
	rep, err := pipeline.Verify(*root, *repeat)
	if rep != nil {
		fmt.Printf("repeat=%d\n", rep.Repeat)
		fmt.Printf("segments=%d\n", countSegments(*root))
		fmt.Printf("resume_ms=%d\n", rep.ElapsedMillis)
		fmt.Printf("output_sha256=%s\n", rep.MasterSHA256)
		fmt.Printf("all_match=%t\n", rep.AllMatch)
	}
	return err
}

func printSummary(s *pipeline.Summary) {
	if s == nil {
		return
	}
	fmt.Printf("fault_offset_bytes=%d\n", s.FaultOffsetBytes)
	fmt.Printf("boundary_skew_ticks=%d\n", s.BoundarySkew)
	fmt.Printf("resume_ms=%d\n", s.ResumeMillis)
	fmt.Printf("segments=%d\n", s.Segments)
	fmt.Printf("committed=%d\n", s.Committed)
	fmt.Printf("output_sha256=%s\n", s.OutputSHA256)
	data, _ := json.MarshalIndent(s.Faults, "", "  ")
	fmt.Printf("faults=%s\n", string(data))
}

// countSegments reads the per-segment report when present.
func countSegments(root string) int {
	data, err := os.ReadFile(pipeline.OutDir(root) + "/reports/segments.json")
	if err != nil {
		return 0
	}
	var rows []map[string]any
	if err := json.Unmarshal(data, &rows); err != nil {
		return 0
	}
	return len(rows)
}
