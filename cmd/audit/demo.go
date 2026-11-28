package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"pairflow/internal/clock"
	"pairflow/internal/pipeline"
	"pairflow/internal/render"
	"pairflow/internal/report"
	"pairflow/internal/subtitle"
	"pairflow/internal/timeline"
)

// demoOptions is the resolved configuration of one delivery run.
type demoOptions struct {
	Out            string
	Rate           clock.FrameRate
	Spec           timeline.FrameSpec
	TargetBPS      int64
	Chunk          int
	SlowConsumerMs int
	InterruptAfter int
	Resume         bool
	ComparePath    string
	CacheDir       string
	CapBytes       int
	CacheBust      bool
}

func (o demoOptions) frameTicks() int64 { return o.Rate.TicksPerFrame }

// totalFrames is a whole number of frames covering the fixture span, so the
// timeline ends exactly on a frame boundary and no partial frame is lost.
func (o demoOptions) totalFrames() int { return fixtureDurationSeconds * o.Rate.Nominal }

func (o demoOptions) timelineTicks() int64 {
	return int64(o.totalFrames()) * o.frameTicks()
}

func runDemo(args []string) int {
	fs := newFlags("demo")
	out := fs.String("out", "/tmp/pairflow-ok", "delivery output directory")
	fps := fs.String("fps", "30000/1001", "frame rate: 24, 25, 30 or 30000/1001")
	target := fs.Int64("target-bps", 800000, "target delivery bitrate")
	chunk := fs.Int("chunk", 8, "checkpoint flush interval in frames")
	slow := fs.Int("slow-consumer-ms", 40, "simulated disk latency per frame")
	interrupt := fs.Int("interrupt-after", 0, "stop after N produced frames (exit 75)")
	resume := fs.Bool("resume", false, "resume from a preserved checkpoint")
	compare := fs.String("compare", "", "reference manifest to prove resume equality")
	capBytes := fs.Int("buffer-bytes", 1<<20, "queue payload byte cap")
	cacheDir := fs.String("cache", "", "cache directory (default OUT/cache)")
	bust := fs.Bool("cache-bust", false, "corrupt the cache after storing, to prove invalidation")
	if err := fs.Parse(args); err != nil {
		return exitInputError
	}
	rate, err := clock.ParseRate(*fps)
	if err != nil {
		fmt.Fprintf(os.Stderr, "demo: %v\n", err)
		return exitInputError
	}
	if *target <= 0 || *chunk <= 0 || *capBytes <= 0 {
		fmt.Fprintf(os.Stderr, "demo: target-bps, chunk and buffer-bytes must be positive\n")
		return exitInputError
	}
	if *resume && *compare == "" {
		fmt.Fprintf(os.Stderr, "demo: --resume requires --compare to prove equality\n")
		return exitInputError
	}
	opts := demoOptions{
		Out: *out, Rate: rate, Spec: timeline.DefaultFrameSpec(),
		TargetBPS: *target, Chunk: *chunk, SlowConsumerMs: *slow,
		InterruptAfter: *interrupt, Resume: *resume, ComparePath: *compare,
		CacheDir: *cacheDir, CapBytes: *capBytes, CacheBust: *bust,
	}
	if opts.CacheDir == "" {
		opts.CacheDir = filepath.Join(opts.Out, "cache")
	}
	return deliver(opts)
}

// runState carries the composed timeline and the delivery track through
// the start / resume / rebuild branches.
type runState struct {
	tl         *timeline.Timeline
	vtt        subtitle.VTTOutput
	sources    []report.Source
	tracks     []timeline.Track
	startTicks int64
	cacheHits  int
	cacheMiss  int
}

func deliver(o demoOptions) int {
	if err := os.MkdirAll(o.Out, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "demo: cannot create output: %v\n", err)
		return exitInputError
	}
	fset, err := generateFixtures(filepath.Join(o.Out, "sources"), o.Rate)
	if err != nil {
		fmt.Fprintf(os.Stderr, "demo: fixtures: %v\n", err)
		return exitInputError
	}
	cache, err := pipeline.NewCache(o.CacheDir)
	if err != nil {
		printFault(err)
		return exitInputError
	}

	st := &runState{}
	inputs := []struct {
		path     string
		track    string
		priority int
	}{
		{fset.Eng, "eng", 0},
		{fset.Chi, "chi", 1},
		{fset.Note, "note", 2},
	}
	for _, in := range inputs {
		raw, rerr := os.ReadFile(in.path)
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "demo: read %s: %v\n", in.path, rerr)
			return exitInputError
		}
		cues, _, perr := loadTrack(in.path, in.track, o.Rate)
		if perr != nil {
			printFault(perr)
			return exitInputError
		}
		hit, cerr := cacheStep(cache, in.path, raw, payloadOf(cues), o.CacheBust)
		if cerr != nil {
			printFault(cerr)
			return exitInputError
		}
		if hit {
			st.cacheHits++
		} else {
			st.cacheMiss++
		}
		st.tracks = append(st.tracks, timeline.Track{Name: in.track, Priority: in.priority, Cues: cues})
		st.sources = append(st.sources, report.Source{
			Name: filepath.Base(in.path), Track: in.track, Priority: in.priority,
			SHA256: render.Sum(raw), Bytes: len(raw), Cues: len(cues), Cached: hit,
		})
		if len(cues) > 0 && st.startTicks == 0 {
			st.startTicks = cues[0].Start
		}
	}
	limit := o.timelineTicks()
	tl, errs := timeline.Compose(st.tracks, limit, o.Rate)
	if len(errs) > 0 {
		printFaults(errs)
		return exitInputError
	}
	st.tl = tl
	st.vtt = subtitle.RenderVTT(allCues(st.tracks), limit)
	if werr := os.WriteFile(filepath.Join(o.Out, "track.vtt"), st.vtt.Data, 0o644); werr != nil {
		fmt.Fprintf(os.Stderr, "demo: write vtt: %v\n", werr)
		return exitInputError
	}
	if o.Resume {
		return resumeRun(o, st)
	}
	return streamAndReport(o, st, 0, nil)
}

// streamAndReport runs the bounded stream from startFrame (with an optional
// resume checkpoint) and writes the manifest on completion.
func streamAndReport(o demoOptions, st *runState, startFrame int, resume *pipeline.Checkpoint) int {
	cfg := pipeline.StreamConfig{
		OutDir:          o.Out,
		FramesDir:       "frames",
		CapBytes:        o.CapBytes,
		ConsumerDelayMs: o.SlowConsumerMs,
		InterruptAfter:  o.InterruptAfter,
		TotalFrames:     o.totalFrames(),
		FrameTicks:      o.frameTicks(),
		Rate:            o.Rate,
		FPS:             o.Rate.String(),
		SourceDigest:    render.Sum(st.vtt.Data),
		DurationTicks:   o.timelineTicks(),
		CheckpointDir:   filepath.Join(o.Out, "checkpoint"),
		StartFrame:      startFrame,
		Resume:          resume,
		Chunk:           o.Chunk,
	}
	sink := pipeline.SinkFunc(func(r pipeline.Record) error {
		return writeFrame(o, r)
	})
	res, rerr := pipeline.Run(context.Background(), st.tl, o.Spec, cfg, sink)
	if rerr != nil {
		printFault(rerr)
		return exitInputError
	}
	if res.Interrupted {
		fmt.Printf("interrupted=true\n")
		fmt.Printf("frames=%d\n", len(res.Frames))
		fmt.Printf("peak_buffer_bytes=%d\n", res.PeakBuffer)
		fmt.Printf("checkpoint=%s\n", filepath.Join(o.Out, "checkpoint", "checkpoint.json"))
		return exitInterrupted
	}
	manifest, merrs := buildManifest(o, st, res)
	if len(merrs) > 0 {
		printFaults(merrs)
		return exitInputError
	}
	manPath := filepath.Join(o.Out, "manifest.json")
	if werr := report.Write(manifest, manPath); werr != nil {
		printFault(werr)
		return exitInputError
	}
	printDelivery(manifest, res, o.Out, st.cacheHits, st.cacheMiss)
	if o.ComparePath != "" {
		ref, lerr := report.Load(o.ComparePath)
		if lerr != nil {
			printFault(lerr)
			return exitInputError
		}
		if cerr := report.Compare(ref, manifest); cerr != nil {
			printFault(cerr)
			fmt.Println("resume_equal=false")
			return exitInputError
		}
		fmt.Println("resume_equal=true")
	}
	return exitOK
}

// resumeRun loads the checkpoint, quarantining a corrupt one and rebuilding.
func resumeRun(o demoOptions, st *runState) int {
	dir := filepath.Join(o.Out, "checkpoint")
	if !pipeline.Exists(dir) {
		fmt.Fprintf(os.Stderr, "demo: --resume requested but no checkpoint at %s\n", dir)
		return exitInputError
	}
	ckpt, cerr := pipeline.LoadCheckpoint(dir)
	if errors.Is(cerr, pipeline.ErrCheckpointCorrupt) {
		qpath, qerr := pipeline.Quarantine(dir)
		if qerr != nil {
			printFault(qerr)
			return exitInputError
		}
		fmt.Printf("resume_checkpoint_corrupt=true\n")
		fmt.Printf("quarantine=%s\n", filepath.Base(qpath))
		fmt.Printf("rebuild_from_scratch=true\n")
		return streamAndReport(o, st, 0, nil)
	}
	if cerr != nil {
		printFault(cerr)
		return exitInputError
	}
	fmt.Printf("resume_from=%d\n", ckpt.NextFrame)
	return streamAndReport(o, st, ckpt.NextFrame, ckpt)
}
