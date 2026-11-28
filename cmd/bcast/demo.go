package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"bcast/internal/audio"
	"bcast/internal/dag"
	"bcast/internal/fixture"
)

// demoCase describes one acceptance scenario.
type demoCase struct {
	name          string
	faults        []string
	audioRate     int
	audioCodec    string
	expectBlocked string // expected first blocked node; "" means expect ok
	twoPhase      bool   // recover case: fail once, then resume from cache
}

func cmdDemo(args []string) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	seed := fs.Int64("seed", 42, "fixture seed")
	faults := fs.String("faults", "duplicate,reorder,burst-loss,bandwidth-saw", "faults for the faults case")
	cache := fs.String("retry-cache", filepath.Join(os.TempDir(), "bcast-cache"), "retry cache dir")
	out := fs.String("out", filepath.Join(os.TempDir(), "bcast-out"), "output dir")
	if err := fs.Parse(args); err != nil {
		return 3
	}
	faultList := splitCSV(*faults)

	cases := []demoCase{
		{name: "normal"},
		{name: "faults", faults: faultList},
		{name: "resample-44k", audioRate: 44100},
		{name: "recover", faults: faultList, twoPhase: true},
		{name: "corrupt-loss", faults: []string{"burst-loss-large"}, expectBlocked: "ingest"},
		{name: "corrupt-codec", audioCodec: "mp3", expectBlocked: "probe"},
		{name: "bad-duration", faults: []string{"bad-duration"}, expectBlocked: "probe"},
	}

	suiteCode := 0
	for _, c := range cases {
		line, code := runDemoCase(c, *seed, *cache, *out)
		fmt.Println(line)
		if code != 0 && suiteCode == 0 {
			suiteCode = code
		}
	}
	if suiteCode == 0 {
		fmt.Println("suite=pass exit=0")
	} else {
		fmt.Printf("suite=fail exit=%d\n", suiteCode)
	}
	return suiteCode
}

// runDemoCase executes one scenario and returns its report line plus the
// suite exit code contribution (0 when the outcome matches expectations).
func runDemoCase(c demoCase, seed int64, cacheRoot, outRoot string) (string, int) {
	caseOut := filepath.Join(outRoot, c.name)
	caseCache := filepath.Join(cacheRoot, c.name)
	fx, err := fixture.Generate(fixture.Options{
		Seed: seed, Dir: filepath.Join(caseOut, "fixture"),
		Faults: c.faults, AudioRate: c.audioRate, AudioCodec: c.audioCodec,
	})
	if err != nil {
		return fmt.Sprintf("case=%s result=error error=%q", c.name, err), 3
	}
	opts := pipelineOpts{
		workDir:    filepath.Join(caseOut, "work"),
		outDir:     caseOut,
		cacheDir:   caseCache,
		fixture:    fx,
		targetKbps: 1600,
	}

	var rep *dag.Report
	var runErr error
	attempts := 0
	duplicates := 0
	if c.twoPhase {
		// Phase 1: mux fails persistently; the run blocks at mux.
		opts.failMux = true
		rep1, err1 := runBatch(context.Background(), fx, opts)
		attempts += totalAttempts(rep1)
		if err1 == nil && totalAttempts(rep1) == 0 {
			// Warm cache from a previous demo run: the batch already
			// recovered; every node is satisfied by the journal.
			rep, runErr = rep1, nil
		} else if err1 == nil || rep1.FirstBlocked != "mux" {
			return fmt.Sprintf("case=%s result=unexpected first_blocked=%s (want mux)", c.name, rep1.FirstBlocked), 2
		} else {
			// Phase 2: same retry cache; completed nodes are skipped, the
			// batch resumes at mux and finishes without duplicate outputs.
			opts.failMux = false
			rep, runErr = runBatch(context.Background(), fx, opts)
			attempts += totalAttempts(rep)
			duplicates = rep.Duplicates
		}
	} else {
		rep, runErr = runBatch(context.Background(), fx, opts)
		attempts = totalAttempts(rep)
		duplicates = rep.Duplicates
	}

	if c.expectBlocked != "" {
		if runErr == nil {
			return fmt.Sprintf("case=%s result=unexpected-ok (want blocked at %s)", c.name, c.expectBlocked), 2
		}
		if rep.FirstBlocked != c.expectBlocked {
			return fmt.Sprintf("case=%s result=blocked first_blocked=%s (want %s) error=%q",
				c.name, rep.FirstBlocked, c.expectBlocked, runErr), 2
		}
		return fmt.Sprintf("case=%s result=blocked first_blocked=%s error_kind=%s attempts=%d",
			c.name, rep.FirstBlocked, kindName(runErr), attempts), 0
	}
	if runErr != nil {
		return fmt.Sprintf("case=%s result=failed first_blocked=%s error=%q",
			c.name, rep.FirstBlocked, runErr), exitCode(runErr)
	}

	// Success path: read back the metrics the verify node produced.
	p := newPaths(opts)
	var vf verifyFile
	if err := readJSON(p.verifyJSON, &vf); err != nil {
		return fmt.Sprintf("case=%s result=error error=%q", c.name, err), 3
	}
	var ingestStats map[string]int
	_ = readJSON(p.ingestStats, &ingestStats)
	var st audio.Stats
	_ = readJSON(p.audioStats, &st)

	fields := []string{
		fmt.Sprintf("case=%s", c.name),
		"result=ok",
		fmt.Sprintf("target_kbps=%d", vf.TargetKbps),
		fmt.Sprintf("actual_kbps=%.1f", vf.ActualKbps),
		fmt.Sprintf("bitrate_delta_pct=%.2f", vf.BitrateDeltaPct),
		fmt.Sprintf("lufs_i=%.2f", vf.LUFSI),
		fmt.Sprintf("true_peak_dbtp=%.2f", vf.TruePeakDBTP),
		fmt.Sprintf("clipped_samples=%d", vf.ClippedSamples),
		fmt.Sprintf("manifest_max_error_us=%d", vf.ManifestMaxErrorUs),
		fmt.Sprintf("audio_samples=%d", vf.AudioSamples),
		fmt.Sprintf("duplicate_packets=%d", ingestStats["duplicate_packets"]),
		fmt.Sprintf("reordered_packets=%d", ingestStats["reordered_packets"]),
		fmt.Sprintf("repaired_packets=%d", ingestStats["repaired_packets"]),
		fmt.Sprintf("burst_missing=%d", fx.Stats["burst_missing"]),
		fmt.Sprintf("missing_channel=%t", st.MissingChannel),
		fmt.Sprintf("silence_ratio=%.4f", st.SilenceRatio),
		"first_blocked=",
		fmt.Sprintf("attempts=%d", attempts),
		fmt.Sprintf("duplicate_outputs=%d", duplicates),
	}
	return strings.Join(fields, " "), 0
}

func totalAttempts(rep *dag.Report) int {
	if rep == nil {
		return 0
	}
	n := 0
	for _, a := range rep.Attempts {
		n += a
	}
	return n
}

func kindName(err error) string {
	return faultKindName(err)
}
