// Package relay orchestrates the demo pipeline: timed records flow through
// bounded queues, are mapped onto the program timeline, aligned across
// bitrates into common cuts, segmented, and checkpointed.
package relay

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"relaycheck/internal/align"
	"relaycheck/internal/audit"
	"relaycheck/internal/clock"
	"relaycheck/internal/fixture"
	"relaycheck/internal/stream"
	"relaycheck/internal/subtitle"
)

// Config holds a demo run's parameters.
type Config struct {
	Out      string
	Seed     int64
	Capacity int
	Inject   map[string]bool
	Resume   bool
}

// pipelineState is shared by the pipeline stages.
type pipelineState struct {
	cfg        *Config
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

func renditionNames() []string {
	n := make([]string, len(fixture.Renditions))
	for i, r := range fixture.Renditions {
		n[i] = r.Name
	}
	return n
}

func runPipeline(cfg *Config) (*pipelineState, error) {
	names := renditionNames()
	st := &pipelineState{
		cfg:        cfg,
		unwrapper:  clock.NewUnwrapper(fixture.FPS, true),
		drift:      clock.NewDriftEstimator("edge-1", "video", 16, clock.R(1, 20), 1_000_000_000),
		wm:         align.NewWatermarks(names...),
		frames:     make(map[string]map[int64][]byte),
		store:      stream.NewStore(cfg.Out),
		startFrame: fixture.StartFrame(),
	}
	st.decider = align.NewDecider(clock.R(fixture.TargetSec, 1), st.wm, names...)

	// Resume keeps only complete-cut checkpoints and skips committed cuts.
	if cfg.Resume {
		cp, ok, err := st.store.Load()
		if err != nil {
			return nil, err
		}
		if ok {
			st.resumeFrom = cp.CutIndex
			st.decider.SkipTo(cp.CutIndex)
			for i, h := range cp.Hashes {
				st.hashes = append(st.hashes, audit.SegmentHash{URI: segmentURI(i), Hash: h})
			}
			resumeFrame := int64(cp.CutIndex) * fixture.FramesPerSeg
			st.unwrapper.SeekDay((st.startFrame + resumeFrame) / clock.FramesPerDay(fixture.FPS, true))
			fmt.Printf("resume: checkpoint cut_index=%d, skipping committed cuts\n", cp.CutIndex)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q1 := stream.NewQueue(cfg.Capacity)
	q2 := stream.NewQueue(cfg.Capacity)
	var wg [3]chan struct{}
	for i := range wg {
		wg[i] = make(chan struct{})
	}
	go func() { defer close(wg[0]); runSource(ctx, cfg, st, q1) }()
	go func() { defer close(wg[1]); runAligner(ctx, st, q1, q2) }()
	go func() { defer close(wg[2]); runSink(ctx, cfg, st, q2) }()
	for _, ch := range wg {
		<-ch
	}
	for _, q := range []*stream.Queue{q1, q2} {
		if n := q.MaxObserved(); n > st.maxBuf {
			st.maxBuf = n
		}
	}
	return st, nil
}

// runSource emits frame events in deterministic round-robin order. With
// missing-keyframe injected, v1's boundary keyframe at t=8s is released one
// second late (before the 2x-target deadline at t=10s).
func runSource(ctx context.Context, cfg *Config, st *pipelineState, q *stream.Queue) {
	defer q.Close()
	start := int64(st.resumeFrom) * fixture.FramesPerSeg
	var delayed *stream.Event
	for f := start; f < fixture.FrameTotal; f++ {
		for ri, rd := range fixture.Renditions {
			ev := stream.Event{
				Seq: f*3 + int64(ri), Node: "edge-1", Track: "video",
				Kind: "frame", Rendition: rd.Name, Frame: f,
				Program:  fixture.ProgramTime(f),
				Keyframe: f%fixture.FramesPerSeg == 0,
				Payload:  fixture.FramePayload(cfg.Seed, ri, f),
			}
			if cfg.Inject["missing-keyframe"] && ri == 1 && f == 4*fixture.FramesPerSeg {
				delayed = &ev
				continue
			}
			if q.Send(ctx, ev) != nil {
				return
			}
		}
		if delayed != nil && f == 4*fixture.FramesPerSeg+30 {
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
		label := (st.startFrame + ev.Frame) % clock.FramesPerDay(fixture.FPS, true)
		abs := st.unwrapper.Unwrap(label) - st.startFrame
		prog := fixture.ProgramTime(abs)
		st.drift.Observe(clock.Sample{
			NodeClock: fixture.NodeClock(ev.Frame, st.cfg.Inject["drift-wrap"]),
			Program:   prog,
		})
		end := prog.Add(fixture.FrameDuration(ev.Frame % fixture.FramesPerSeg))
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
	for _, rd := range fixture.Renditions {
		var data []byte
		if !cut.Gap {
			m := st.frames[rd.Name]
			for f := int64(cut.Index) * fixture.FramesPerSeg; f < int64(cut.Index+1)*fixture.FramesPerSeg; f++ {
				data = append(data, m[f]...)
				delete(m, f)
			}
		}
		out.Send(ctx, stream.Event{Kind: "segment", Rendition: rd.Name,
			Seq: int64(cut.Index), Payload: data, Keyframe: cut.Gap})
	}
}

// runSink writes segment files, records hashes and checkpoints each
// committed cut. With slow-sink injected it sleeps per event, filling the
// bounded queues to prove backpressure.
func runSink(ctx context.Context, cfg *Config, st *pipelineState, in *stream.Queue) {
	for {
		ev, ok := in.Recv(ctx)
		if !ok {
			return
		}
		if cfg.Inject["slow-sink"] {
			time.Sleep(2 * time.Millisecond)
		}
		if st.resumeFrom > int(ev.Seq) {
			continue // committed by the previous run
		}
		uri := fmt.Sprintf("%s/seg_%05d.ts", ev.Rendition, ev.Seq)
		path := filepath.Join(cfg.Out, uri)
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
	return fmt.Sprintf("%s/seg_%05d.ts", fixture.Renditions[i%3].Name, i/3)
}

// processSubtitles parses the VTT source in small chunks, splits cues at
// the cut boundaries and writes one VTT segment per cut.
func processSubtitles(cfg *Config) ([]clock.Error, int, []audit.SegmentHash, error) {
	p := subtitle.NewVTTParser("edge-1", "subs")
	src := fixture.SubtitleSource(cfg.Inject["vtt-truncate"])
	for i := 0; i < len(src); i += 7 { // arbitrary small chunks
		end := i + 7
		if end > len(src) {
			end = len(src)
		}
		p.Write([]byte(src[i:end]))
	}
	p.Close()
	cues := p.Cues()
	bounds := fixture.CutBoundaries()
	split := subtitle.SplitCues(cues, bounds)
	var hashes []audit.SegmentHash
	for i, segCues := range split {
		uri := fmt.Sprintf("subs/seg_%05d.vtt", i)
		data := subtitle.RenderVTT(segCues, bounds[i])
		path := filepath.Join(cfg.Out, uri)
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
