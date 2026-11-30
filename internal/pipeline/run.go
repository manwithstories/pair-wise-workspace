package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/asticode/go-astits"

	"mediad/internal/clock"
	"mediad/internal/demux"
	"mediad/internal/fixture"
	"mediad/internal/graph"
	"mediad/internal/ingest"
	"mediad/internal/manifest"
	"mediad/internal/remux"
	"mediad/internal/subtitle"
	"mediad/internal/track"
)

// runState is the shared, mutex-guarded intermediate state of one run.
type runState struct {
	mu sync.Mutex

	fix  *fixture.Fixture
	base clock.Base

	drift     driftTable
	driftSegs []manifest.DriftRecord
	wrapCount int64

	ingestRep ingest.Report
	rebuilt   []byte

	demuxRes *demux.Result
	timeline *demux.Timeline

	cues   []subtitle.Cue
	format subtitle.Format

	mapResult *track.Mapping
	frames    *track.FrameIndex
	aligned   []manifest.CueRecord
	syncError float64
	tolerance int64

	remuxRes    *remux.Result
	laneDigest  string
	remuxDigest string
	outBytes    []byte
	truncatedAt int
	uselog      bool

	manifestPath string
	outputPath   string
	inputHash    string
	outputHash   string
}

func runPipeline(ctx context.Context, cfg Configuration) (*Metrics, error) {
	return RunWithState(ctx, cfg, &runState{})
}

// RunWithState runs the pipeline while exposing the intermediate state; used
// by tests and by the demo's diagnostics.
func RunWithState(ctx context.Context, cfg Configuration, st *runState) (*Metrics, error) {
	m := &Metrics{Seed: cfg.Seed, Tracks: cfg.Tracks, Faults: sortedCopy(cfg.Faults)}
	finish := func(err error) (*Metrics, error) {
		st.mu.Lock()
		decorate(m, st)
		st.mu.Unlock()
		m.gate()
		return m, err
	}

	fix, err := fixture.Generate(fixture.Options{
		Seed: cfg.Seed, Duration: cfg.Duration, Tracks: cfg.Tracks,
		Faults: cfg.Faults, Rate: cfg.Rate, DriftPPM: cfg.DriftPPM,
	})
	if err != nil {
		m.ExitCode = ExitInput
		m.Errors = append(m.Errors, err.Error())
		return finish(inputf("fixture: %w", err))
	}
	if err := checkResourceLimits(int64(len(fix.TS))); err != nil {
		m.ExitCode = ExitInput
		m.Errors = append(m.Errors, err.Error())
		return finish(err)
	}
	st.fix = fix
	st.base = clock.NewBase(fix.Rate)
	m.Rate = fix.Rate.String()
	m.DurationMS = fix.Duration.Milliseconds()
	m.Notes = append(m.Notes, fix.Notes...)

	// Input digest is computed up front so it is reported even when the run
	// fails before the manifest node executes.
	inMan := manifest.New("demo", cfg.Seed)
	inMan.AddInput("capture.ts", fix.TS)
	inMan.AddInput("retransmit.log", []byte(fix.Log))
	inMan.AddInput(fix.SubsName, fix.Subs)
	st.inputHash = inMan.InputHash
	m.InputSHA256 = st.inputHash

	plan, err := buildPlan()
	if err != nil {
		return finish(err)
	}
	runner := &graph.Runner{
		Plan:        plan,
		Concurrency: cfg.Concurrency,
		BackoffBase: time.Millisecond,
		BackoffMax:  50 * time.Millisecond,
		Tasks: map[string]graph.Task{
			"clock":    func(ctx context.Context) error { return st.runClock() },
			"ingest":   func(ctx context.Context) error { return st.runIngest() },
			"demux":    func(ctx context.Context) error { return st.runDemux(ctx) },
			"subtitle": func(ctx context.Context) error { return st.runSubtitle() },
			"track":    func(ctx context.Context) error { return st.runTrack() },
			"remux":    func(ctx context.Context) error { return st.runRemux(ctx) },
			"manifest": func(ctx context.Context) error { return st.runManifest(cfg) },
		},
	}
	rep := runner.Run(ctx)
	// An input fault that the pipeline explicitly handled (a truncated capture
	// delivered with its intact prefix) sets the exit code without tripping
	// the dependency-failure path.
	st.mu.Lock()
	// Delivering a degraded stream (truncated tail or unrecovered packets) is
	// an input-damage outcome: the pipeline completes and reports markers,
	// but the exit code signals damaged input rather than a missed metric.
	handledInputFault := st.truncatedAt > 0 || st.ingestRep.LostAfter > 0
	st.mu.Unlock()
	st.mu.Lock()
	m.RetryCount = rep.Retries
	m.NodeCount = len(rep.Order)
	m.NodeLatenciesMS = map[string]float64{}
	var lats []float64
	for id, d := range rep.Latencies {
		ms := float64(d.Microseconds()) / 1000
		m.NodeLatenciesMS[id] = round(ms, 3)
		lats = append(lats, ms)
	}
	m.P95LatencyMS = round(percentile(lats, 0.95), 3)
	if rep.FirstBlocked != "" {
		m.BlockedDependency = rep.FirstBlocked
		m.BlockedDownstream = rep.BlockedDownstream
	}
	st.mu.Unlock()
	// Collect node errors in topological order.
	inputErr := false
	for _, id := range rep.Order {
		res := rep.Results[id]
		if res.Err == nil {
			continue
		}
		m.Errors = append(m.Errors, fmt.Sprintf("%s: %v", id, res.Err))
		if IsInputError(res.Err) {
			inputErr = true
		}
	}
	st.mu.Lock()
	decorate(m, st)
	st.mu.Unlock()
	switch {
	case inputErr:
		m.ExitCode = ExitInput
	case rep.FirstBlocked != "":
		m.ExitCode = ExitMetrics
	case handledInputFault:
		m.ExitCode = ExitInput
	default:
		m.ExitCode = ExitOK
	}
	m.gate()
	return m, rep.Err()
}

// buildPlan returns the demo dependency graph.
func buildPlan() (*graph.Plan, error) {
	return graph.New([]graph.Node{
		{ID: "clock", MaxTries: 1},
		{ID: "ingest", MaxTries: 2},
		{ID: "demux", Depends: []string{"ingest"}, MaxTries: 1},
		{ID: "subtitle", MaxTries: 1},
		{ID: "track", Depends: []string{"clock", "demux", "subtitle"}, MaxTries: 1},
		{ID: "remux", Depends: []string{"track"}, MaxTries: 1},
		{ID: "manifest", Depends: []string{"remux", "clock", "ingest"}, MaxTries: 1},
	})
}

// decorate copies intermediate state into the metrics snapshot.
func decorate(m *Metrics, st *runState) {
	if st.fix != nil {
		m.InputSHA256 = st.inputHash
	}
	m.OutputSHA256 = st.outputHash
	m.RemuxSamples = 0
	if st.remuxRes != nil {
		m.PacketCount = st.remuxRes.Packets
		m.RemuxSamples = st.remuxRes.SamplesWritten
	}
	if st.demuxRes != nil {
		m.SampleCount = len(st.demuxRes.Samples)
		if st.demuxRes.PacketCount > 0 && m.PacketCount == 0 {
			m.PacketCount = st.demuxRes.PacketCount
		}
		m.ContinuityGaps = st.demuxRes.Gaps
		for _, pid := range st.demuxRes.UnknownPIDs {
			m.UnknownPIDs = append(m.UnknownPIDs, fmt.Sprintf("0x%04x", pid))
		}
	}
	if st.timeline != nil {
		m.WrapCount = st.timeline.Wraps
	}
	m.SubtitleCues = len(st.cues)
	m.SyncErrorMS = round(st.syncError, 3)
	m.DriftSegments = len(st.driftSegs)
	if len(st.driftSegs) > 0 {
		m.DriftPPM = st.driftSegs[len(st.driftSegs)/2].PPMActual
	}
	m.LostBefore = st.ingestRep.LostBefore
	m.LostAfter = st.ingestRep.LostAfter
	m.Retransmitted = st.ingestRep.Retransmitted
	m.GapCount = len(st.ingestRep.Gaps)
	if st.truncatedAt > 0 {
		// A truncated capture is delivered with its intact prefix and an
		// explicit gap marker at the cut offset.
		m.GapCount++
		m.TruncatedBytes = len(st.fix.TS) - st.truncatedAt
	}
	if g, ok := st.ingestRep.FirstGap(); ok {
		m.FirstGapSeq = int64(g.First)
	} else {
		m.FirstGapSeq = -1
	}
	m.LossRecoveryRate = round(st.ingestRep.RecoveryRate(), 6)
	m.ManifestPath = st.manifestPath
	m.OutputPath = st.outputPath
}

// round rounds v to the given number of decimals deterministically.
func round(v float64, decimals int) float64 {
	p := math.Pow10(decimals)
	return math.Round(v*p) / p
}

// percentile returns the nearest-rank percentile of vals (0..1).
func percentile(vals []float64, q float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	rank := int(math.Ceil(q*float64(len(s)))) - 1
	if rank < 0 {
		rank = 0
	}
	if rank >= len(s) {
		rank = len(s) - 1
	}
	return s[rank]
}

// ---- node implementations ----

func (st *runState) runClock() error {
	fix := st.fix
	pid := fix.Tracks[0].PID
	est := clock.NewDriftEstimator()
	up := clock.NewUnwrapper(st.base.Wrap)
	arrivals := append([]fixture.Arrival(nil), fix.Arrivals...)
	sort.SliceStable(arrivals, func(i, j int) bool { return arrivals[i].Wall < arrivals[j].Wall })
	for _, a := range arrivals {
		if a.PID != pid {
			continue
		}
		tick, _ := up.Unwrap(a.PTS)
		est.AddSample(tick, a.Wall)
	}
	st.mu.Lock()
	st.drift = newDriftTable(est.Segments())
	st.wrapCount = up.Wraps()
	for _, s := range st.drift.segs {
		st.driftSegs = append(st.driftSegs, s)
	}
	st.mu.Unlock()
	return nil
}

// driftTable is a frozen view of the drift estimator. Later nodes read only
// this snapshot, so scheduling skew between the clock and remux tasks cannot
// change corrections mid-run and therefore cannot change output digests.
type driftTable struct {
	segs []manifest.DriftRecord
}

func newDriftTable(segs []clock.DriftSegment) driftTable {
	t := driftTable{}
	for _, s := range segs {
		t.segs = append(t.segs, manifest.DriftRecord{
			StartTick: s.StartTick, EndTick: s.EndTick, PPMActual: s.PPMActual,
			PPMApplied: s.PPMApplied, TickOffset: s.TickOffset, Reason: s.Reason,
		})
	}
	return t
}

// offset computes the accumulated correction at input tick t.
func (t driftTable) offset(tick int64) int64 {
	var total int64
	for _, s := range t.segs {
		dur := tick - s.StartTick
		if dur < 0 {
			dur = 0
		}
		if span := s.EndTick - s.StartTick; dur > span {
			dur = span
		}
		total += clock.NewRat(s.PPMApplied*dur, 1_000_000).Int()
	}
	return total
}

// Correct maps an input tick onto the drift-corrected axis.
func (t driftTable) Correct(tick int64) int64 { return tick + t.offset(tick) }

func (st *runState) runIngest() error {
	ts := st.fix.TS
	if rem := len(ts) % 188; rem != 0 {
		// A truncated capture is delivered with the intact prefix; the cut is
		// preserved in the report instead of silently discarding bytes.
		st.mu.Lock()
		st.truncatedAt = len(ts) - rem
		st.mu.Unlock()
		ts = ts[:len(ts)-rem]
	}
	// First pass without the retransmission log to detect holes; a stream
	// with holes fails this attempt and is retried by the scheduler, which is
	// how retry_count reflects real recovery work.
	rebuilt, rep, err := ingest.Rebuild(ts, nil)
	if err != nil {
		return inputf("ingest: %w", err)
	}
	if len(rep.Gaps) > 0 && !st.uselog {
		st.uselog = true
		return fmt.Errorf("ingest: %d continuity gap(s) detected, retrying with retransmission log", len(rep.Gaps))
	}
	if st.uselog {
		rebuilt, rep, err = ingest.Rebuild(ts, mustLog(st.fix.Log))
		if err != nil {
			return inputf("ingest: %w", err)
		}
	}
	st.mu.Lock()
	st.ingestRep = rep
	st.rebuilt = rebuilt
	st.mu.Unlock()
	return nil
}

func mustLog(text string) *ingest.Log {
	l, err := ingest.ParseLog(strings.NewReader(text))
	if err != nil || l == nil {
		return &ingest.Log{ByPID: map[uint16][]ingest.Rec{}}
	}
	return l
}

func (st *runState) runDemux(ctx context.Context) error {
	res, err := demux.Demux(ctx, bytesReader(st.rebuilt))
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		// A continuity gap after ingest recovery means the spliced stream is
		// still not clean; retrying with the unresolved holes tolerated lets
		// the DAG's backoff and retry accounting handle transient damage.
		var trunc *demux.TruncationError
		if errors.As(err, &trunc) && res != nil {
			// The truncation error still carries the decoded prefix; keep it
			// and report the cut rather than failing the run.
			st.mu.Lock()
			st.truncatedAt = len(st.rebuilt)
			st.mu.Unlock()
			err = nil
		} else {
			return inputf("demux: %w", err)
		}
	}
	tl := res.UnwrapTimestamps(st.base)
	st.mu.Lock()
	st.demuxRes = res
	st.timeline = tl
	st.mu.Unlock()
	if len(res.UnknownPIDs) > 0 {
		for _, pid := range res.UnknownPIDs {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			_ = pid
		}
	}
	return nil
}

func (st *runState) runSubtitle() error {
	cues, format, err := subtitle.Parse(st.fix.SubsName, st.fix.Subs)
	if err != nil {
		return inputf("%w", err)
	}
	st.mu.Lock()
	st.cues = cues
	st.format = format
	st.mu.Unlock()
	return nil
}

func (st *runState) runTrack() error {
	st.mu.Lock()
	res, tl, cues := st.demuxRes, st.timeline, st.cues
	drift := st.drift
	st.mu.Unlock()
	if res == nil || tl == nil {
		return errors.New("track: prerequisites missing")
	}
	mapping, err := track.Build(res.Streams, res.PCRPID, res.Samples, tl)
	if err != nil {
		return fmt.Errorf("track: %w", err)
	}
	// Unified timeline: drift-correct the unwrapped ticks. The anchor's raw
	// first tick defines the program origin; subtracting it after correction
	// would bake the startup drift error into every later subtitle boundary.
	anchorFirst := int64(-1)
	for i := range res.Samples {
		s := res.Samples[i]
		if s.PID != mapping.Anchor || tl.PTS[i] < 0 {
			continue
		}
		if anchorFirst < 0 {
			anchorFirst = tl.PTS[i]
		}
	}
	if anchorFirst < 0 {
		return errors.New("track: anchor lane has no timestamps")
	}
	var frameTicks []int64
	for i := range res.Samples {
		s := res.Samples[i]
		if s.PID != mapping.Anchor || tl.PTS[i] < 0 {
			continue
		}
		frameTicks = append(frameTicks, drift.Correct(tl.PTS[i])-anchorFirst)
	}
	frames := track.NewFrameIndex(frameTicks)
	tol := track.Tolerance(st.base)
	aligned := make([]manifest.CueRecord, 0, len(cues))
	var maxErr int64
	for _, c := range cues {
		start := subtitle.Ticks(c.Start)
		end := subtitle.Ticks(c.End)
		as, errS, _ := frames.AlignToFrames(start, tol)
		ae, errE, _ := frames.AlignToFrames(end, tol)
		if errS > maxErr {
			maxErr = errS
		}
		if errE > maxErr {
			maxErr = errE
		}
		aligned = append(aligned, manifest.CueRecord{
			Index: c.Index, Start: start, End: end, Aligned: as,
			ErrorPPM: clock.NewRat((as-start)*1_000_000, st.base.TickHz).Int(),
		})
		_ = ae
	}
	st.mu.Lock()
	st.mapResult = mapping
	st.frames = frames
	st.aligned = aligned
	st.tolerance = tol
	// Convert ticks to milliseconds: 90 ticks per ms at 90 kHz.
	st.syncError = float64(maxErr) * 1000 / float64(st.base.TickHz)
	st.mu.Unlock()
	return nil
}

func (st *runState) runRemux(ctx context.Context) error {
	st.mu.Lock()
	res, mapping, drift, tl := st.demuxRes, st.mapResult, st.drift, st.timeline
	st.mu.Unlock()
	if res == nil || mapping == nil || tl == nil {
		return errors.New("remux: prerequisites missing")
	}
	lanes := make([]remux.Lane, 0, len(mapping.Tracks))
	anchorFirst := int64(-1)
	for i := range res.Samples {
		if res.Samples[i].PID == mapping.Anchor && tl.PTS[i] >= 0 {
			anchorFirst = tl.PTS[i] // raw origin, matching the track stage
			break
		}
	}
	if anchorFirst < 0 {
		return errors.New("remux: no anchor timestamp")
	}
	byPID := map[uint16]*remux.Lane{}
	for _, t := range mapping.Tracks {
		l := remux.Lane{PID: t.PID, StreamType: astits.StreamType(t.StreamType), Kind: t.Kind}
		byPID[t.PID] = &l
	}
	var pcrPID uint16
	for _, t := range mapping.Tracks {
		if t.BaseVideo {
			pcrPID = t.PID
		}
	}
	for i := range res.Samples {
		s := res.Samples[i]
		l := byPID[s.PID]
		if l == nil {
			continue
		}
		ns := s
		if tl.PTS[i] >= 0 {
			ns.PTS = drift.Correct(tl.PTS[i]) - anchorFirst
		}
		if tl.DTS[i] >= 0 {
			ns.DTS = drift.Correct(tl.DTS[i]) - anchorFirst
		}
		// Only the anchor lane carries PCRs; PCR must match those samples'
		// normalized PTS or a decoder sees a clock discontinuity.
		if ns.HasPCR && s.PID == pcrPID && ns.PTS >= 0 {
			ns.PCRBase = ns.PTS
		}
		l.Samples = append(l.Samples, ns)
	}
	for pid := range byPID {
		lanes = append(lanes, *byPID[pid])
	}
	sort.Slice(lanes, func(i, j int) bool { return lanes[i].PID < lanes[j].PID })
	// Diagnostic digest of the exact lane inputs (deterministic ordering).
	lh := sha256.New()
	for _, l := range lanes {
		fmt.Fprintf(lh, "pid=%04x n=%d\n", l.PID, len(l.Samples))
		for _, sm := range l.Samples {
			fmt.Fprintf(lh, "%d:%d:%d:", sm.PTS, sm.DTS, len(sm.Data))
			lh.Write(sm.Data)
		}
	}
	st.mu.Lock()
	st.laneDigest = hex.EncodeToString(lh.Sum(nil))
	st.mu.Unlock()
	var buf writeBuffer
	rr, err := remux.Write(ctx, &buf, lanes, remux.Options{PCRPID: pcrPID})
	if err != nil {
		return fmt.Errorf("remux: %w", err)
	}
	st.mu.Lock()
	st.remuxRes = rr
	st.remuxDigest = rr.SHA256
	st.outBytes = buf.Bytes()
	st.outputHash = rr.SHA256
	st.mu.Unlock()
	return nil
}

func (st *runState) runManifest(cfg Configuration) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	mf := manifest.New("demo", cfg.Seed)
	mf.AddInput("capture.ts", st.fix.TS)
	mf.AddInput("retransmit.log", []byte(st.fix.Log))
	mf.AddInput(st.fix.SubsName, st.fix.Subs)
	mf.AddOutput("remux.ts", st.outBytes)
	if cfg.OutDir != "" {
		// Persist the remuxed stream alongside the manifest so outputs can be
		// inspected and re-hashed independently.
		path := filepath.Join(cfg.OutDir, "remux.ts")
		if err := os.WriteFile(path, st.outBytes, 0o644); err != nil {
			return fmt.Errorf("manifest: writing remux output: %w", err)
		}
		st.outputPath = path
	}
	mf.Drift = append(mf.Drift, st.driftSegs...)
	for _, g := range st.ingestRep.Gaps {
		mf.Gaps = append(mf.Gaps, manifest.GapRecord{PID: g.PID, Missing: g.Missing, First: g.First, Last: g.Last})
	}
	mf.Subtitles = append(mf.Subtitles, st.aligned...)
	mf.Notes = append(mf.Notes, st.fix.Notes...)
	if st.ingestRep.LostAfter > 0 {
		g, _ := st.ingestRep.FirstGap()
		mf.Note("delivered with %d unrecovered gap(s); first missing seq %d on PID 0x%04x", len(st.ingestRep.Gaps), g.First, g.PID)
	}
	if cfg.OutDir != "" {
		if path, err := mf.WriteFile(cfg.OutDir, "manifest.json"); err == nil {
			st.manifestPath = path
		}
	}
	// Recompute digests from the final manifest so they match its contents.
	st.outputHash = mf.OutputHash
	return nil
}
