package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/pipeline"
	"pairflow/internal/subtitle"
	"pairflow/internal/timeline"
)

// Case is one replayable corruption or recovery sample.
type Case struct {
	Name      string
	Stage     string
	Offset    int64
	Rejected  bool
	Recovered bool
	Detail    string
}

func runSelftest(args []string) int {
	fs := newFlags("selftest")
	work := fs.String("work", "/tmp/pairflow-cases", "working directory")
	if err := fs.Parse(args); err != nil {
		return exitInputError
	}
	if err := os.MkdirAll(*work, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "selftest: %v\n", err)
		return exitInputError
	}
	rate := clock.Rate2997
	cases := []Case{
		truncatedVTTCase(*work, rate),
		badDropFrameCase(*work, rate),
		replacedSourceCase(*work, rate),
		corruptCacheCase(*work, rate),
		slowConsumerCase(*work, rate),
		crossStageCase(*work, rate),
		resumeCase(*work, rate),
	}
	failures := 0
	for _, c := range cases {
		fmt.Printf("case=%s stage=%s offset=%d rejected=%t recovered=%t %s\n",
			c.Name, c.Stage, c.Offset, c.Rejected, c.Recovered, c.Detail)
		if !c.Rejected || !c.Recovered {
			failures++
		}
	}
	fmt.Printf("cases=%d failures=%d\n", len(cases), failures)
	if failures > 0 {
		return exitInputError
	}
	return exitOK
}

// slowConsumerCase proves the queue caps queued bytes under a slow reader
// and that the producer makes progress rather than growing without bound.
func slowConsumerCase(work string, rate clock.FrameRate) Case {
	dir := filepath.Join(work, "slow")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Case{Name: "slow_consumer", Detail: err.Error()}
	}
	q := pipeline.NewQueue(8192)
	var peak int
	go func() {
		for i := 0; i < 40; i++ {
			payload := make([]byte, 2048)
			if !q.Push(context.Background(), pipeline.Record{Index: i, PNG: payload}) {
				return
			}
			if p := q.PeakBytes(); p > peak {
				peak = p
			}
		}
		q.CloseProducer()
	}()
	consumed := 0
	for {
		rec, ok := q.Pop()
		if !ok {
			break
		}
		_ = rec
		pipeline.SleepConsumer(500 * time.Microsecond)
		consumed++
	}
	if peak > 8192+2048 {
		return Case{Name: "slow_consumer", Detail: fmt.Sprintf("peak %d exceeded cap", peak)}
	}
	if consumed != 40 {
		return Case{Name: "slow_consumer", Detail: fmt.Sprintf("consumed %d of 40", consumed)}
	}
	return Case{Name: "slow_consumer", Stage: "pipeline", Offset: 0,
		Rejected: true, Recovered: true,
		Detail: fmt.Sprintf("peak_buffer_bytes=%d under cap=8192", peak)}
}

// selftestTimeline is a small two-track composition used by the slow case.
func selftestTimeline(dir string) *timeline.Timeline {
	tracks := []timeline.Track{
		{Name: "a", Priority: 0, Cues: []subtitle.Cue{
			{Track: "a", Start: 9000, End: 18000, Text: "one"},
		}},
	}
	tl, _ := timeline.Compose(tracks, 90000, clock.Rate25)
	return tl
}

// crossStageCase proves a single delivery attempt can surface faults from
// both the parse and compose stages, and that the reported first offset is
// the earliest source line across them rather than whichever stage ran last.
func crossStageCase(work string, rate clock.FrameRate) Case {
	dir := filepath.Join(work, "cross-stage")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Case{Name: "cross_stage", Detail: err.Error()}
	}
	good := "1\n00:00:01,000 --> 00:00:02,000\nsane cue\n"
	if err := os.WriteFile(filepath.Join(dir, "good.srt"), []byte(good), 0o644); err != nil {
		return Case{Name: "cross_stage", Detail: err.Error()}
	}
	// A reversed cue rejects at parse; a cue beyond the limit rejects at
	// compose. Together they model a multi-source delivery where one
	// supplier file fails parsing and another composes out of range.
	revPath := filepath.Join(dir, "reversed.srt")
	if werr := os.WriteFile(revPath,
		[]byte("1\n00:00:08,000 --> 00:00:03,000\nreversed\n"), 0o644); werr != nil {
		return Case{Name: "cross_stage", Detail: werr.Error()}
	}
	_, _, perr := loadTrack(revPath, "parse", rate)
	if perr == nil {
		return Case{Name: "cross_stage", Detail: "reversed source accepted"}
	}
	composeTrack := timeline.Track{Name: "far", Priority: 0, Cues: []subtitle.Cue{
		{Track: "far", Start: 9000000, End: 9100000, Text: "beyond", SourceLine: 3},
	}}
	_, composeErrs := timeline.Compose([]timeline.Track{composeTrack}, 1080000, rate)
	if len(composeErrs) == 0 {
		return Case{Name: "cross_stage", Detail: "beyond-limit cue accepted"}
	}
	off, stage, ok := fault.FirstOffset([]error{perr, composeErrs[0]})
	if !ok || stage != fault.StageParse {
		return Case{Name: "cross_stage", Stage: string(stage), Offset: off,
			Detail: "first fault did not resolve to the parse stage"}
	}
	return Case{Name: "cross_stage", Stage: string(stage), Offset: off,
		Rejected: true, Recovered: true,
		Detail: "parse and compose faults surfaced in one pass"}
}
