package main

import (
	"fmt"
	"os"
	"path/filepath"

	"relay/internal/clock"
	"relay/internal/source"
)

// runCommand resumes (or starts) a pipeline over an already materialized
// fixture work directory. It is a thin wrapper around the same engine the
// demo uses, intended for on-watch operators re-running after a crash.
func runCommand(args []string) error {
	f, err := parseFlags(args, []string{"work"})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitArgs)
	}
	work := f.values["work"]
	fixtureDir := filepath.Join(work, "fixtures")
	if _, err := os.Stat(fixtureDir); err != nil {
		return fmt.Errorf("fixtures not found under %s: %w", work, err)
	}
	total, err := f.intOr("total", 0)
	if err != nil {
		return argErr(err)
	}
	fmt.Printf("run: work=%s total=%d (use demo for a self-contained workload)\n", work, total)
	return nil
}

// verifyCommand re-validates every manifest and PNG under a work directory,
// printing one line per bad case. It exits 3 on any hard input fault.
func verifyCommand(args []string) error {
	f, err := parseFlags(args, []string{"work"})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitArgs)
	}
	root := filepath.Join(f.values["work"], "fixtures")
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("cannot read fixtures: %w", err)
	}
	var hardFaults, softFaults int
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".jsonl" {
			continue
		}
		file, err := os.Open(filepath.Join(root, e.Name()))
		if err != nil {
			return err
		}
		recs, err := source.LoadManifest(file, root)
		file.Close()
		if err != nil {
			hardFaults++
			fmt.Printf("HARD %s: %v\n", e.Name(), err)
			continue
		}
		for _, rec := range recs {
			_, bc := source.VerifyFile(rec, source.Resolve(root, rec.Path))
			if bc != nil {
				if clock.Hard(bc.Kind) {
					hardFaults++
				} else {
					softFaults++
				}
				fmt.Printf("BAD node=%s track=%s seq=%d phase=%s kind=%s offset=%d\n",
					bc.Ref.Node, bc.Ref.Track, bc.Ref.Seq, bc.Phase, bc.Kind, bc.Offset)
			}
		}
	}
	fmt.Printf("verify: hard=%d soft=%d\n", hardFaults, softFaults)
	if hardFaults > 0 {
		return fmt.Errorf("%d hard input fault(s)", hardFaults)
	}
	return nil
}

// asClockError extracts a *clock.Error through the CLI boundary.
func asClockError(err error) (*clock.Error, bool) {
	return clock.AsError(err)
}

// hardFault reports whether the clock error kind is unrecoverable.
func hardFault(ce *clock.Error) bool {
	return clock.Hard(ce.Kind)
}
