package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"relay/internal/pipeline"
	"relay/internal/sample"
	"relay/internal/timeline"
)

// errInterrupted mirrors pipeline.ErrInterrupted at the CLI boundary.
var errInterrupted = errors.New("interrupted")

// injectPlan maps the four fault classes onto specific (track,seq) targets.
type injectPlan struct {
	trunc  [2]int64 // track, seq
	crc    [2]int64
	digest [2]int64
	cache  bool
}

func defaultInject() injectPlan {
	return injectPlan{
		trunc:  [2]int64{0, 30},
		crc:    [2]int64{0, 60},
		digest: [2]int64{0, 90},
		cache:  true,
	}
}

func runDemo(args []string) error {
	f, err := parseFlags(args, []string{"seed", "tracks", "frames", "work"})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitArgs)
	}
	seed, err := f.intOr("seed", 41)
	if err != nil {
		return argErr(err)
	}
	tracks, err := f.intOr("tracks", 3)
	if err != nil {
		return argErr(err)
	}
	frames, err := f.intOr("frames", 240)
	if err != nil {
		return argErr(err)
	}
	interruptAfter, err := f.intOr("interrupt-after", frames/2)
	if err != nil {
		return argErr(err)
	}
	inject := f.stringOr("inject", "all")
	work := f.values["work"]
	if inject == "none" {
		return buildAndRun(work, seed, int(tracks), frames, interruptAfter, injectPlan{}, false)
	}
	return buildAndRun(work, seed, int(tracks), frames, interruptAfter, defaultInject(), inject == "all" || inject == "cache")
}

func argErr(err error) error {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(exitArgs)
	return nil
}

// buildAndRun materializes fixtures, validates them to collect input bad
// cases, then drives the pipeline through interruption and resume.
//
// The cache-tamper fault needs a blob the resume engine will actually read,
// so the sequence is: (0) warm-up run fills the whole content cache;
// (1) tamper one cached blob and reset the checkpoint; (2) interrupted run
// up to interrupt-after; (3) resume that re-reads the cache, quarantines
// the tampered blob and recomputes it; (4) independent full rerun compared
// frame-by-frame.
func buildAndRun(work string, seed int64, tracks int, frames, interruptAfter int64, plan injectPlan, doCache bool) error {
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	fixtureDir := filepath.Join(work, "fixtures")
	cfg := sample.DefaultConfig(seed, tracks, frames)

	assets, badCases := generateWithFaults(cfg, plan)
	if _, err := sample.WriteMaterialized(fixtureDir, assets); err != nil {
		return err
	}
	// Re-validate every frame through the source subsystem so bad cases
	// carry real offsets/chunk positions rather than generator assumptions.
	badCases = validateFixtures(fixtureDir, assets, badCases)

	layers := demoLayers()
	runDir := filepath.Join(work, "run")
	base := pipeline.Config{
		WorkDir: runDir, CanvasW: cfg.Width, CanvasH: cfg.Height,
		OutRate: cfg.Rate, Layers: layers, Total: frames,
	}

	// Phase 0: warm-up fills the content cache for every output frame.
	warmEng, err := pipeline.NewEngine(base)
	if err != nil {
		return err
	}
	if err := ingestHealthy(warmEng, assets); err != nil {
		return err
	}
	if _, err := warmEng.Run(); err != nil {
		return err
	}
	// Capture the cache id of a frame the resume phase will actually read
	// (idx >= interrupt-after), then reset the checkpoint so the
	// interrupted run starts clean while the cache stays warm.
	targetCacheID := warmEng.Checkpoint().Results()[interruptAfter].CacheID
	if err := os.Remove(filepath.Join(runDir, "checkpoint.json")); err != nil && !os.IsNotExist(err) {
		return err
	}

	// Phase 1: inject the cache content-rewrite fault on a resume-range blob.
	if doCache {
		tamperCacheBlob(runDir+"/cache", targetCacheID)
	}

	// Phase 2: interrupted child run.
	childCfg := base
	childCfg.Interrupt = func(idx int64) bool { return idx == interruptAfter }
	childEng, err := pipeline.NewEngine(childCfg)
	if err != nil {
		return err
	}
	if err := ingestHealthy(childEng, assets); err != nil {
		return err
	}
	done, err := childEng.Run()
	if err != nil && !errors.Is(err, pipeline.ErrInterrupted) {
		return err
	}
	if !done && errors.Is(err, pipeline.ErrInterrupted) {
		// The interrupted child exits 75 by contract; the parent re-executes
		// the resume inline and still finishes 0.
		fmt.Fprintf(os.Stderr, "child interrupted after frame %d (exit 75 in subprocess model)\n", interruptAfter)
	}

	// Phase 3: resume in a fresh engine over the same work dir. The cache
	// is warm, so resume is cheap; the tampered blob is quarantined here.
	resumeStart := time.Now()
	resumeEng, err := pipeline.NewEngine(base)
	if err != nil {
		return err
	}
	if err := ingestHealthy(resumeEng, assets); err != nil {
		return err
	}
	if _, err := resumeEng.Run(); err != nil {
		return err
	}
	resumeMS := time.Since(resumeStart).Milliseconds()
	for _, bc := range resumeEng.RecordedBadCases() {
		badCases = append(badCases, bc)
	}

	// Phase 4: independent full rerun in a separate dir; compare hashes.
	rerunDir := filepath.Join(work, "rerun")
	rerunEng, err := pipeline.NewEngine(pipeline.Config{
		WorkDir: rerunDir, CanvasW: cfg.Width, CanvasH: cfg.Height,
		OutRate: cfg.Rate, Layers: layers, Total: frames,
	})
	if err != nil {
		return err
	}
	if err := ingestHealthy(rerunEng, assets); err != nil {
		return err
	}
	if _, err := rerunEng.Run(); err != nil {
		return err
	}

	report := resumeEng.BuildReport(resumeMS, rerunEng.Checkpoint().Results())
	// Input-layer bad cases are counted separately from cache faults.
	report = mergeInputBadCases(report, badCases)
	printReport(report)
	if !report.RerunEqual || report.Duplicates != 0 {
		return fmt.Errorf("acceptance invariants failed: rerun_equal=%v duplicates=%d",
			report.RerunEqual, report.Duplicates)
	}
	return nil
}

func demoLayers() []timeline.LayerSpec {
	return []timeline.LayerSpec{
		{Track: "main", Z: 0, Width: 640, Height: 360, Opacity: 255, HoldMS: 1_000_000},
		{Track: "logo", Z: 1, X: 12, Y: 12, Width: 80, Height: 45, Opacity: 200, HoldMS: 1_000_000},
	}
}

func printReport(r pipeline.Report) {
	fmt.Printf("bad_cases=%d\n", r.BadCases)
	fmt.Printf("frame_loc=%s\n", r.FrameLocated)
	fmt.Printf("trunc_offset_error=%d\n", r.TruncOffsetErrs)
	fmt.Printf("resume_frames=%d\n", r.ResumeFrames)
	fmt.Printf("resume_ms=%d\n", r.ResumeMS)
	fmt.Printf("output_sha256=%s\n", r.OutputSHA256)
	fmt.Printf("rerun_equal=%t\n", r.RerunEqual)
	fmt.Printf("duplicates=%d\n", r.Duplicates)
}
