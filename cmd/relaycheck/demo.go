package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"relaycheck/internal/align"
	"relaycheck/internal/audit"
	"relaycheck/internal/clock"
	"relaycheck/internal/stream"
	"relaycheck/internal/subtitle"
)

// demoConfig holds the demo run parameters.
type demoConfig struct {
	out      string
	seed     int64
	capacity int
	inject   map[string]bool
	resume   bool
}

// demoResult carries the audit metrics.
type demoResult struct {
	playlistsOK, playlistsTotal int
	kfHits, kfTotal             int
	segsOK, segsTotal           int
	recovered, injected         int
	discontinuities             int
	maxBuffer                   int64
	recoveries                  []string
}

// pipelineState is shared by the pipeline stages.
type pipelineState struct {
	cfg        *demoConfig
	unwrapper  *clock.Unwrapper
	drift      *clock.DriftEstimator
	wm         *align.Watermarks
	decider    *align.Decider
	frames     map[string]map[int64][]byte // rendition -> frame -> payload
	hashes     []audit.SegmentHash
	store      *stream.Store
	startFrame int64
	resumeFrom int
	maxBuf     int64
}

func runPipeline(cfg *demoConfig) (*pipelineState, error) {
	names := []string{renditions[0].name, renditions[1].name, renditions[2].name}
	st := &pipelineState{
		cfg:        cfg,
		unwrapper:  clock.NewUnwrapper(demoFPS, true),
		drift:      clock.NewDriftEstimator("edge-1", "video", 16, clock.R(1, 20), 1_000_000_000),
		wm:         align.NewWatermarks(names...),
		frames:     make(map[string]map[int64][]byte),
		store:      stream.NewStore(cfg.out),
		startFrame: startFrame(),
	}
	st.decider = align.NewDecider(clock.R(demoTargetSec, 1), st.wm, names...)

	// Resume: keep only complete-cut checkpoints, skip committed cuts.
	if cfg.resume {
		if cp, ok, err := st.store.Load(); err != nil {
			return nil, err
		} else if ok {
			st.resumeFrom = cp.CutIndex
			st.decider.SkipTo(cp.CutIndex)
			for i, h := range cp.Hashes {
				st.hashes = append(st.hashes, audit.SegmentHash{URI: segmentURI(i), Hash: h})
			}
			resumeFrame := int64(cp.CutIndex) * demoFramesSeg
			st.unwrapper.SeekDay((st.startFrame + resumeFrame) / clock.FramesPerDay(demoFPS, true))
			fmt.Printf("resume: checkpoint cut_index=%d, skipping %d committed cuts\n", cp.CutIndex, cp.CutIndex)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q1 := stream.NewQueue(cfg.capacity)
	q2 := stream.NewQueue(cfg.capacity)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); runSource(ctx, cfg, st, q1) }()
	go func() { defer wg.Done(); runAligner(ctx, st, q1, q2) }()
	go func() { defer wg.Done(); runSink(ctx, cfg, st, q2) }()
	wg.Wait()
	for _, q := range []*stream.Queue{q1, q2} {
		if n := q.MaxObserved(); n > st.maxBuf {
			st.maxBuf = n
		}
	}
	return st, nil
}

// runSource emits frame events in deterministic round-robin order. With
// missing-keyframe injected, v1's boundary keyframe at t=8s is released one
// second late (before the 2x-target deadline).
func runSource(ctx context.Context, cfg *demoConfig, st *pipelineState, q *stream.Queue) {
	defer q.Close()
	start := int64(st.resumeFrom) * demoFramesSeg
	var delayed *stream.Event
	for f := start; f < demoFrameTotal; f++ {
		for ri, rd := range renditions {
			ev := stream.Event{
				Seq: f*3 + int64(ri), Node: "edge-1", Track: "video",
				Kind: "frame", Rendition: rd.name, Frame: f,
				Program:  programTime(f),
				Keyframe: f%demoFramesSeg == 0,
				Payload:  framePayload(cfg.seed, ri, f),
			}
			if cfg.inject["missing-keyframe"] && ri == 1 && f == 4*demoFramesSeg {
				delayed = &ev // release after frame 270 (t≈9s), deadline is t=10s
				continue
			}
			if q.Send(ctx, ev) != nil {
				return
			}
		}
		if delayed != nil && f == 4*demoFramesSeg+30 {
			if q.Send(ctx, *delayed) != nil {
				return
			}
			delayed = nil
		}
	}
	if delayed != nil {
		q.Send(ctx, *delayed)
	}
}

// runAligner maps clocks, tracks watermarks/keyframes and commits cuts.
func runAligner(ctx context.Context, st *pipelineState, in, out *stream.Queue) {
	defer out.Close()
	for {
		ev, ok := in.Recv(ctx)
		if !ok {
			return
		}
		label := (st.startFrame + ev.Frame) % clock.FramesPerDay(demoFPS, true)
		abs := st.unwrapper.Unwrap(label) - st.startFrame
		prog := programTime(abs)
		st.drift.Observe(clock.Sample{NodeClock: nodeClock(ev.Frame, st.cfg.inject["drift-wrap"]), Program: prog})
		end := prog.Add(frameDuration(ev.Frame % demoFramesSeg))
		st.wm.Update(ev.Rendition, end)
		if ev.Keyframe {
			st.decider.ObserveKeyframe(ev.Rendition, prog)
		}
		m := st.frames[ev.Rendition]
		if m == nil {
			m = make(map[int64][]byte)
			st.frames[ev.Rendition] = m
		}
		m[ev.Frame] = ev.Payload
		for _, cut := range st.decider.TryCommit() {
			st.emitSegments(ctx, out, cut)
		}
	}
}

// emitSegments assembles one segment per rendition for a committed cut.
func (st *pipelineState) emitSegments(ctx context.Context, out *stream.Queue, cut align.Cut) {
	for _, rd := range renditions {
		var data []byte
		if !cut.Gap {
			m := st.frames[rd.name]
			for f := int64(cut.Index) * demoFramesSeg; f < int64(cut.Index+1)*demoFramesSeg; f++ {
				data = append(data, m[f]...)
				delete(m, f)
			}
		}
		out.Send(ctx, stream.Event{Kind: "segment", Rendition: rd.name,
			Seq: int64(cut.Index), Payload: data, Keyframe: cut.Gap})
	}
}

// runSink writes segment files, records hashes and checkpoints each
// committed cut. With slow-sink injected it sleeps per event, filling the
// bounded queues to prove backpressure.
func runSink(ctx context.Context, cfg *demoConfig, st *pipelineState, in *stream.Queue) {
	for {
		ev, ok := in.Recv(ctx)
		if !ok {
			return
		}
		if cfg.inject["slow-sink"] {
			time.Sleep(2 * time.Millisecond)
		}
		uri := fmt.Sprintf("%s/seg_%05d.ts", ev.Rendition, ev.Seq)
		path := filepath.Join(cfg.out, uri)
		if st.resumeFrom > int(ev.Seq) {
			continue // committed by the previous run
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return
		}
		if err := os.WriteFile(path, ev.Payload, 0o644); err != nil {
			return
		}
		st.hashes = append(st.hashes, audit.SegmentHash{URI: uri, Hash: audit.SHA256Bytes(ev.Payload)})
		st.store.Save(stream.Checkpoint{CutIndex: int(ev.Seq) + 1, Hashes: hashList(st.hashes)})
	}
}

func hashList(h []audit.SegmentHash) []string {
	out := make([]string, len(h))
	for i, x := range h {
		out[i] = x.Hash
	}
	return out
}

// segmentURI maps a media hash index back to its URI for resume.
func segmentURI(i int) string {
	return fmt.Sprintf("%s/seg_%05d.ts", renditions[i%3].name, i/3)
}

// processSubtitles parses the VTT source, splits cues at the cut boundaries
// and writes one VTT segment per cut. Returns parser errors and cue count.
func processSubtitles(cfg *demoConfig) ([]clock.Error, int, []audit.SegmentHash, error) {
	p := subtitle.NewVTTParser("edge-1", "subs")
	src := subtitleSource(cfg.inject["vtt-truncate"])
	for i := 0; i < len(src); i += 7 { // arbitrary small chunks
		end := i + 7
		if end > len(src) {
			end = len(src)
		}
		p.Write([]byte(src[i:end]))
	}
	p.Close()
	cues := p.Cues()
	bounds := cutBoundaries()
	split := subtitle.SplitCues(cues, bounds)
	var hashes []audit.SegmentHash
	for i, segCues := range split {
		uri := fmt.Sprintf("subs/seg_%05d.vtt", i)
		data := subtitle.RenderVTT(segCues, bounds[i])
		path := filepath.Join(cfg.out, uri)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, 0, nil, err
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			return nil, 0, nil, err
		}
		hashes = append(hashes, audit.SegmentHash{URI: uri, Hash: audit.SHA256Bytes([]byte(data))})
	}
	return p.Errors, len(cues), hashes, nil
}
