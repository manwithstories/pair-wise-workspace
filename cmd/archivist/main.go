// Command archivist restores archival timed metadata and emits auditable HLS
// manifests. It has no GUI dependencies: every operation is a subcommand with
// terminal output.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/fixture"
	"archivist/internal/pipeline"
)

func main() {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		os.Exit(pipeline.ExitFatal)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "fixture":
		err = runFixture(args)
	case "ingest":
		err = runIngest(args, false)
	case "resume":
		err = runIngest(args, true)
	case "verify":
		err = runVerify(args)
	case "help", "-h", "--help":
		usage(os.Stdout)
		return
	default:
		fmt.Fprintf(os.Stderr, "archivist: unknown command %q\n", cmd)
		usage(os.Stderr)
		os.Exit(pipeline.ExitFatal)
	}
	if err != nil {
		var de *diag.Error
		if errors.As(err, &de) {
			fmt.Fprintf(os.Stderr, "archivist: %s\n", de.Error())
		} else {
			fmt.Fprintf(os.Stderr, "archivist: %v\n", err)
		}
		os.Exit(exitCode(err))
	}
}

func exitCode(err error) int {
	if errors.Is(err, pipeline.ErrInterrupted) {
		return pipeline.ExitInterrupted
	}
	return pipeline.ExitFatal
}

func usage(w *os.File) {
	fmt.Fprint(w, `usage: archivist <command> [flags]

commands:
  fixture   generate a deterministic archival sample tree
  ingest    parse, index, align and emit manifests
  resume    continue an interrupted ingest from its checkpoint
  verify    compare a resumed run's manifests with a clean run's

exit codes: 0 complete, 75 interrupted by --interrupt-after, 2 fatal input
`)
}

func runFixture(args []string) error {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	out := fs.String("out", "", "output directory (required)")
	seed := fs.Int64("seed", 0, "deterministic seed")
	damage := fs.String("damage", "none", "damage classes: none, all, or a comma list")
	segments := fs.Int("segments", fixture.DefaultSegments, "segments per representation")
	if err := fs.Parse(args); err != nil {
		return paramErr(err.Error())
	}
	if *out == "" {
		return paramErr("fixture: --out is required")
	}
	dmg, err := fixture.ParseDamage(*damage)
	if err != nil {
		return paramErr(err.Error())
	}
	g, err := fixture.Generate(fixture.Config{
		Out:      *out,
		Seed:     *seed,
		Segments: *segments,
		Damage:   dmg,
	})
	if err != nil {
		return paramErr(err.Error())
	}
	fmt.Printf("fixture_root=%s\n", g.Root)
	fmt.Printf("fixture_seed=%d\n", *seed)
	fmt.Printf("fixture_segments=%d\n", g.SegmentCount)
	fmt.Printf("fixture_source_sha256=%s\n", strings.TrimPrefix(g.SourceDigest, "sha256:"))
	fmt.Printf("fixture_files=%d\n", len(g.Files))
	if len(g.Injected) > 0 {
		fmt.Printf("fixture_damage=%s\n", strings.Join(g.Injected, ","))
	}
	return nil
}

func runIngest(args []string, resume bool) error {
	name := "ingest"
	if resume {
		name = "resume"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	input := fs.String("input", "", "input fixture directory (required)")
	work := fs.String("work", "", "work directory (required)")
	chunk := fs.Int("chunk-events", 256, "events per checkpointed chunk")
	strict := fs.Bool("strict", false, "stop on the first recoverable finding")
	interrupt := fs.Int("interrupt-after", 0, "simulate interruption after N committed chunks")
	if err := fs.Parse(args); err != nil {
		return paramErr(err.Error())
	}
	if *input == "" || *work == "" {
		return paramErr(name + ": --input and --work are required")
	}
	if *chunk <= 0 {
		return paramErr(name + ": --chunk-events must be positive")
	}
	if resume && *interrupt > 0 {
		return paramErr("resume: --interrupt-after is only valid for ingest")
	}
	rep, err := pipeline.Run(pipeline.Options{
		Input:          *input,
		Work:           *work,
		ChunkEvents:    *chunk,
		Strict:         *strict,
		InterruptAfter: *interrupt,
	})
	if errors.Is(err, pipeline.ErrInterrupted) {
		fmt.Printf("status=interrupted\n")
		fmt.Printf("committed_chunks=%d\n", rep.CommittedChunks)
		fmt.Printf("resume_ms=%d\n", rep.ResumeMillis)
		return err
	}
	if err != nil {
		return err
	}
	fmt.Printf("bad_inputs=%d\n", rep.BadInputs)
	if rep.HasFirstOffset {
		fmt.Printf("first_bad_offset=%d\n", rep.FirstBadOffset)
	} else {
		fmt.Printf("first_bad_offset=-\n")
	}
	fmt.Printf("offset_error_bytes=%d\n", rep.OffsetErrorBytes)
	fmt.Printf("representations=%d\n", rep.Representations)
	fmt.Printf("alignment_error_ticks=%d\n", rep.AlignmentErrorTicks)
	fmt.Printf("resumed=%t\n", rep.Resumed)
	fmt.Printf("chunks_committed=%d\n", rep.CommittedChunks)
	fmt.Printf("duplicate_events=%d\n", rep.DuplicateEvents)
	fmt.Printf("total_events=%d\n", rep.TotalEvents)
	fmt.Printf("segments=%d\n", rep.Segments)
	fmt.Printf("subtitle_segments=%d\n", rep.SubtitleSegments)
	fmt.Printf("output_sha256=%s\n", rep.OutputSHA256)
	fmt.Printf("resume_ms=%d\n", rep.ResumeMillis)
	return nil
}

func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	work := fs.String("work", "", "resumed work directory (required)")
	against := fs.String("against", "", "clean work directory (required)")
	if err := fs.Parse(args); err != nil {
		return paramErr(err.Error())
	}
	if *work == "" || *against == "" {
		return paramErr("verify: --work and --against are required")
	}
	resumedOut := filepath.Join(*work, "out")
	cleanOut := filepath.Join(*against, "out")
	vr, err := pipeline.VerifyAgainst(resumedOut, cleanOut)
	if err != nil {
		return err
	}
	fmt.Printf("sha256_equal=%t\n", vr.Equal)
	fmt.Printf("output_sha256=%s\n", vr.ResumedSHA256)
	fmt.Printf("clean_sha256=%s\n", vr.CleanSHA256)
	fmt.Printf("timeline_events_resumed=%d\n", vr.ResumedEvents)
	fmt.Printf("timeline_events_clean=%d\n", vr.CleanEvents)
	if !vr.Equal {
		sorted := append([]string(nil), vr.Differences...)
		sort.Strings(sorted)
		fmt.Printf("differences=%d\n", len(sorted))
		for _, d := range sorted {
			fmt.Printf("diff=%s\n", d)
		}
		return paramErr("manifests differ between resumed and clean runs")
	}
	return nil
}

func paramErr(msg string) error {
	return diag.New("cli", diag.KindParam, "", diag.UnknownOffset, clock.Range{}, false, false, errors.New(msg))
}
