// Command archive is the terminal adapter of the media archive
// library. It only generates sample fixtures and runs/verifies pipeline
// jobs; all functionality is available as a reusable library.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"archive/internal/fixture"
	"archive/internal/pipeline"
)

func main() {
	os.Exit(run(os.Args))
}

func run(argv []string) int {
	if len(argv) < 2 {
		usage()
		return pipeline.ExitInputRejected
	}
	cmd := argv[1]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	work := fs.String("work", "", "work directory (required)")
	seed := fs.Int64("seed", 37, "deterministic seed")
	stopAfter := fs.Int("stop-after-chunk", 0, "commit N chunks then exit 75 (demo)")
	chunkSize := fs.Int("chunk-size", 64, "index entries per chunk")
	window := fs.Int("window", 64, "packets per repair/hash segment")
	if err := fs.Parse(argv[2:]); err != nil {
		return pipeline.ExitInputRejected
	}
	if *work == "" {
		fmt.Fprintln(os.Stderr, "--work is required")
		return pipeline.ExitInputRejected
	}
	cfg := pipeline.Config{
		WorkDir:        *work,
		Seed:           *seed,
		ChunkSize:      *chunkSize,
		SegmentWindow:  *window,
		StopAfterChunk: *stopAfter,
	}

	switch cmd {
	case "demo":
		assets := filepath.Join(*work, "assets")
		if err := fixture.Generate(assets, *seed); err != nil {
			fmt.Fprintln(os.Stderr, "fixture generation:", err)
			return pipeline.ExitInputRejected
		}
		cfg.StopAfterChunk = *stopAfter
		rep, code, err := pipeline.Run(cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pipeline:", err)
			return code
		}
		if code == pipeline.ExitStopped {
			fmt.Printf("interrupted=clean stop_after_chunk=%d resumable=1\n", *stopAfter)
			return code
		}
		printReport(rep)
		return code
	case "resume":
		cfg.StopAfterChunk = 0
		rep, code, err := pipeline.Run(cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pipeline:", err)
			return code
		}
		printReport(rep)
		return code
	case "verify":
		m, code, err := pipeline.Verify(cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "verify:", err)
			return code
		}
		fmt.Printf("roundtrip_match=%.2f%%\n", m.RoundtripMatch)
		fmt.Printf("rap_hit=%.2f%% (queries=%d)\n", m.RAPHit, m.RAPQueries)
		fmt.Printf("segment_hash_match=%d/%d\n", m.SegmentMatch, m.SegmentTotal)
		for i, h := range m.SegmentHashes {
			fmt.Printf("segment_sha256[%02d]=%s\n", i, h)
		}
		fmt.Printf("resume_equal=%d\n", m.ResumeEqual)
		fmt.Printf("quarantined=%d\n", m.Quarantined)
		return code
	default:
		usage()
		return pipeline.ExitInputRejected
	}
}

func printReport(rep *pipeline.Report) {
	if rep == nil {
		return
	}
	fmt.Printf("assets=%d tracks=%d segments=%d quarantined=%d chunks=%d errors=%d\n",
		len(rep.Assets), len(rep.Tracks), len(rep.Segments), rep.Quarantined,
		len(rep.ChunkDigests), len(rep.Errors))
	for _, e := range rep.Errors {
		fmt.Printf("error code=%s asset=%s stream=%d packet=%d offset=%d chunk=%d recoverable=%v %s\n",
			e.Code, e.AssetID, e.StreamIndex, e.PacketIndex, e.ByteOffset, e.ChunkNo, e.Recoverable, e.Detail)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: archive <demo|resume|verify> --work DIR [--seed N] [--stop-after-chunk N] [--chunk-size N] [--window N]")
}
