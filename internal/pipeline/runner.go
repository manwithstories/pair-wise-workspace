// Package pipeline wires the stages with bounded channels so a slow downstream
// stage pushes back on the packet reader instead of buffering the whole
// archive. Every goroutine is tracked and waited for on exit, and all astiav
// resources are released when a run stops or is cancelled.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"archivectl/internal/checkpoint"
	"archivectl/internal/clock"
	"archivectl/internal/fingerprint"
	"archivectl/internal/manifest"
	"archivectl/internal/media"
	"archivectl/internal/model"
	"archivectl/internal/rtpf"
	"archivectl/internal/segment"
	"archivectl/internal/silence"
	"archivectl/internal/transcode"
)

// Config is the resolved run configuration.
type Config struct {
	InputPath     string
	OutDir        string
	TargetBitrate int
	Queue         int
	ReorderWindow int
	StopAfter     int
	Resume        bool
	SegmentMax    time.Duration
	SegmentMin    time.Duration
	SilenceDBFS   float64
	SilenceMinMS  int
	VideoSSRC     uint32
	AudioSSRC     uint32
	VideoPT       uint8
	AudioPT       uint8
	VideoSpec     media.VideoSpec
	AudioSpec     media.AudioSpec
	Transcode     transcode.Options
}

// DefaultConfig mirrors the documented CLI defaults.
func DefaultConfig() Config {
	return Config{
		TargetBitrate: 1_200_000,
		Queue:         8,
		ReorderWindow: 16,
		SegmentMin:    2 * time.Second,
		SegmentMax:    6 * time.Second,
		SilenceDBFS:   -45,
		SilenceMinMS:  500,
		VideoSSRC:     0x0badcafe,
		AudioSSRC:     0x0badf00d,
		VideoPT:       96,
		AudioPT:       111,
		VideoSpec:     media.DefaultVideoSpec(),
		AudioSpec:     media.DefaultAudioSpec(),
		Transcode:     transcode.DefaultOptions(),
	}
}

// Validate checks the configuration bounds.
func (c *Config) Validate() error {
	if c.Queue < 1 || c.Queue > 64 {
		return fmt.Errorf("queue %d outside [1,64]", c.Queue)
	}
	if c.ReorderWindow < 1 || c.ReorderWindow > 64 {
		return fmt.Errorf("reorder window %d outside [1,64]", c.ReorderWindow)
	}
	if c.SegmentMin < 2*time.Second || c.SegmentMax > 10*time.Second || c.SegmentMax < c.SegmentMin {
		return fmt.Errorf("segment range %v..%v outside 2s..10s", c.SegmentMin, c.SegmentMax)
	}
	if c.StopAfter < 0 {
		return fmt.Errorf("stop-after must not be negative")
	}
	c.Transcode.TargetBitrate = c.TargetBitrate
	return c.Transcode.Validate()
}

// RunResult summarises a completed or paused run.
type RunResult struct {
	ManifestPath   string
	ManifestSHA256 string
	Quality        manifest.Quality
	Counters       manifest.Counters
	Faults         model.Snapshot
	Paused         bool
	Segments       int
	CommittedIDs   []int
	PeakMemoryMB   int64
	Duration       time.Duration
}

// runner owns the per-run mutable state.
type runner struct {
	cfg    Config
	faults *model.FaultLog
	tl     *clock.Timeline
	store  *checkpoint.Store
	state  *checkpoint.State
	engine *transcode.Engine
	tmpDir string

	vdec *transcode.VideoDecoder
	adec *transcode.AudioDecoder

	vframes []media.VideoElement
	aframes []media.AudioFrame
	seg     *segment.Cutter
	det     *silence.Detector

	// Audio is accumulated per open segment and released when it closes.
	audioBuf []transcode.AudioFrame

	segments          []manifest.SegmentProduct
	globalSil         []silence.Silence
	dedupIndex        map[string]int
	sourceOf          map[string][]fingerprint.SourceRange
	bytesSoFar        int64
	committed         int
	durationMS        int64
	counters          manifest.Counters
	started           time.Time
	params            fingerprint.Params
	peakMem           int64
	frameIdx          int
	videoFrames       int
	lastFrameUS       int64
	segmentEndFrameUS map[int]int64
	audioFrames       int
	unknownAudioMSAcc int64
	paused            bool
	skipped           int
	manifestPath      string
	manifestSum       string
}

// Run executes the pipeline until completion, pause or a fatal error.
func Run(ctx context.Context, cfg Config) (*RunResult, error) {
	if err := cfg.Validate(); err != nil {
		return nil, &model.UnrecoverableError{Fault: model.NewFault(model.ClassConfigMissing, nil, err.Error()), Err: err}
	}
	absIn, err := filepath.Abs(cfg.InputPath)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(absIn)
	if err != nil || st.IsDir() {
		return nil, &model.UnrecoverableError{Fault: model.NewFault(model.ClassConfigMissing, nil, "input not readable"), Err: err}
	}
	absOut, err := filepath.Abs(cfg.OutDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absOut, 0o755); err != nil {
		return nil, model.ClassifyIO(err, nil, "create output directory")
	}
	r := &runner{
		cfg:               cfg,
		faults:            model.NewFaultLog(),
		store:             checkpoint.New(absOut),
		dedupIndex:        map[string]int{},
		sourceOf:          map[string][]fingerprint.SourceRange{},
		started:           time.Now(),
		segmentEndFrameUS: map[int]int64{},
	}
	r.params = fingerprint.Params{
		TargetBitrate: cfg.TargetBitrate,
		AudioCodec:    cfg.AudioSpec.Codec,
		VideoCodec:    cfg.VideoSpec.Codec,
		SegmentMaxMS:  cfg.SegmentMax.Milliseconds(),
		ThresholdDBFS: cfg.SilenceDBFS,
	}
	r.tmpDir = filepath.Join(absOut, ".work")
	if err := os.MkdirAll(r.tmpDir, 0o755); err != nil {
		return nil, model.ClassifyIO(err, nil, "create work directory")
	}
	if stale, _ := filepath.Glob(filepath.Join(r.tmpDir, "*.part")); len(stale) > 0 {
		for _, s := range stale {
			os.Remove(s)
		}
	}

	inputDigest, size, err := checkpoint.InputDigest(absIn)
	if err != nil {
		return nil, model.ClassifyIO(err, nil, "digest input")
	}
	if cfg.Resume {
		prev, err := r.store.Load()
		if err != nil {
			return nil, &model.UnrecoverableError{Fault: model.NewFault(model.ClassCheckpointMismatch, nil, err.Error()), Err: err}
		}
		if prev == nil {
			return nil, &model.UnrecoverableError{Fault: model.NewFault(model.ClassCheckpointMismatch, nil, "resume requested without a checkpoint")}
		}
		if err := prev.Verify(inputDigest, r.params.Key(), size); err != nil {
			return nil, &model.UnrecoverableError{Fault: model.NewFault(model.ClassCheckpointMismatch, nil, err.Error()), Err: err}
		}
		r.state = prev
	} else {
		os.Remove(filepath.Join(absOut, manifest.FileName))
		os.Remove(r.store.Path())
		if ents, err := os.ReadDir(r.tmpDir); err == nil {
			for _, e := range ents {
				os.Remove(filepath.Join(r.tmpDir, e.Name()))
			}
		}
		if ents, err := os.ReadDir(absOut); err == nil {
			for _, e := range ents {
				if filepath.Ext(e.Name()) == ".mkv" {
					os.Remove(filepath.Join(absOut, e.Name()))
				}
			}
		}
		r.state = &checkpoint.State{InputDigest: inputDigest, ParamDigest: r.params.Key(), InputSize: size}
	}

	r.engine, err = transcode.NewEngine(cfg.Transcode, cfg.VideoSpec, cfg.AudioSpec, r.tmpDir)
	if err != nil {
		return nil, err
	}
	defer r.engine.Close()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	runErr := r.execute(runCtx, cancel, absIn, absOut)
	res := r.result()
	if runErr == nil && !r.paused {
		// A completed run rewrites the manifest deterministically and marks the
		// checkpoint complete.
		if err := r.persist(absOut, true); err != nil {
			return res, err
		}
		res.ManifestPath, res.ManifestSHA256 = r.manifestPath, r.manifestSum
	} else if r.paused {
		runErr = model.ErrPaused
	}
	if res.ManifestPath == "" && r.manifestPath != "" {
		res.ManifestPath, res.ManifestSHA256 = r.manifestPath, r.manifestSum
	}
	return res, runErr
}

// result assembles the run summary.
func (r *runner) result() *RunResult {
	return &RunResult{
		Counters:     r.counters,
		Faults:       r.faults.Snapshot(),
		Paused:       r.paused,
		Segments:     len(r.segments),
		CommittedIDs: r.committedIDs(),
		PeakMemoryMB: atomic.LoadInt64(&r.peakMem),
		Duration:     time.Since(r.started),
		Quality:      r.quality(),
	}
}

func (r *runner) committedIDs() []int {
	ids := make([]int, 0, len(r.state.Segments))
	for _, s := range r.state.Segments {
		ids = append(ids, s.Index)
	}
	sort.Ints(ids)
	return ids
}

// execute drives the stages and finalises the run.
func (r *runner) execute(ctx context.Context, cancel context.CancelFunc, inputPath, outDir string) (err error) {
	if err = r.scanClock(inputPath); err != nil {
		return err
	}
	r.tl.Finalize()
	r.tl.RaiseMissingFaults(r.faults)

	r.seg = segment.New(segment.Config{Min: r.cfg.SegmentMin, Max: r.cfg.SegmentMax}, r.tl, r.cfg.VideoSSRC)
	r.det = silence.New(silence.Config{ThresholdDBFS: r.cfg.SilenceDBFS, MinDurationMS: r.cfg.SilenceMinMS}, r.cfg.AudioSpec)
	if r.vdec, err = transcode.NewVideoDecoder(r.cfg.VideoSpec, r.cfg.Transcode.Threads); err != nil {
		return err
	}
	defer r.vdec.Close()
	if r.adec, err = transcode.NewAudioDecoder(r.cfg.AudioSpec); err != nil {
		return err
	}
	defer r.adec.Close()

	r.restoreCommitted()

	f, err := os.Open(inputPath)
	if err != nil {
		return model.ClassifyIO(err, nil, "open input")
	}
	defer f.Close()
	reader, err := rtpf.NewReader(f)
	if err != nil {
		return err
	}

	pktCh := make(chan *rtpf.Record, r.cfg.Queue)
	stageCh := make(chan *element, r.cfg.Queue)
	errCh := make(chan error, 2)
	stopReading := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := r.readStage(ctx, reader, pktCh, stopReading); err != nil {
			select {
			case errCh <- err:
			default:
			}
		}
		close(pktCh)
	}()
	go func() {
		defer wg.Done()
		if err := r.depacketizeStage(ctx, pktCh, stageCh); err != nil {
			select {
			case errCh <- err:
			default:
			}
		}
		close(stageCh)
	}()
	// On pause the consumer stops reading; cancel so producers unblock and
	// the deferred close of stopReading lets the reader exit too.
	consumeErr := r.consumeStage(ctx, stageCh, outDir)
	if r.paused {
		cancel()
	}
	close(stopReading)
	wg.Wait()
	if r.paused {
		return model.ErrPaused
	}
	select {
	case ee := <-errCh:
		if ee != nil {
			return ee
		}
	default:
	}
	if consumeErr != nil {
		return consumeErr
	}

	// Close the trailing range and commit it.
	closed, ferr := r.seg.Finish()
	if ferr != nil && !errors.Is(ferr, segment.ErrNoKeyframe) {
		return ferr
	}
	for _, s := range closed {
		if r.state.Has(s.Index) {
			continue
		}
		if err := r.emitSegment(ctx, s, outDir); err != nil {
			return err
		}
		if r.cfg.StopAfter > 0 && r.committed >= r.cfg.StopAfter {
			r.paused = true
			return model.ErrPaused
		}
	}
	r.globalSil = r.det.Finish().Silences
	return nil
}

// restoreCommitted reloads the manifest products of an earlier paused run.
func (r *runner) restoreCommitted() {
	if !r.cfg.Resume {
		return
	}
	r.segments = r.state.Products()
	r.committed = len(r.segments)
	for _, s := range r.segments {
		r.bytesSoFar += s.Bytes
		if s.ToUS/1000 > r.durationMS {
			r.durationMS = s.ToUS / 1000
		}
		if s.Fingerprint.Value != "" {
			if _, ok := r.dedupIndex[s.Fingerprint.Value]; !ok {
				r.dedupIndex[s.Fingerprint.Value] = s.Index
			}
		}
		for _, src := range s.SourceRanges {
			r.sourceOf[s.Fingerprint.Value] = append(r.sourceOf[s.Fingerprint.Value], src)
		}
	}
}

// persist writes the manifest and then the checkpoint.
func (r *runner) persist(outDir string, complete bool) error {
	m := r.buildManifest()
	path, sum, err := manifest.WriteAtomically(outDir, m)
	if err != nil {
		return model.ClassifyIO(err, nil, "write manifest")
	}
	r.manifestPath = path
	r.manifestSum = sum
	r.state.ManifestSHA256 = sum
	r.state.NextSegment = r.seg.NextIndex()
	r.state.Counters = r.counters
	r.state.Complete = complete
	r.state.UpdatedAt = ""
	return r.store.Save(r.state)
}

// buildManifest assembles the manifest from run state.
func (r *runner) buildManifest() *manifest.Manifest {
	m := &manifest.Manifest{
		Version:   manifest.Version,
		CreatedAt: manifest.NowStable(time.Unix(0, 0)),
		Input: manifest.InputInfo{
			Path:      r.cfg.InputPath,
			Size:      r.state.InputSize,
			SHA256:    r.state.InputDigest,
			Records:   r.counters.Received,
			Truncated: r.counters.Truncated > 0,
		},
		Params:    r.params,
		Segments:  r.segments,
		Silence:   r.globalSil,
		Uncertain: r.tl.UncertainIntervals(),
		Counters:  r.counters,
		Quality:   r.quality(),
	}
	for _, sp := range r.tl.Specs() {
		m.Streams = append(m.Streams, manifest.StreamInfo{Kind: string(sp.Kind), SSRC: fmt.Sprintf("%08x", sp.SSRC), Rate: sp.Rate})
	}
	snap := r.faults.Snapshot()
	m.Faults = manifest.FaultSummary{Counts: snap.Counts, Samples: snap.Samples, Status: map[string]string{}}
	for c := range snap.Counts {
		m.Faults.Status[c] = string(model.FaultClass(c).DefaultSeverity())
	}
	m.CommittedIDs = r.committedIDs()
	return m
}

// quality computes the reviewer facing numbers.
func (r *runner) quality() manifest.Quality {
	q := manifest.Quality{
		BitrateTarget:    int64(r.cfg.TargetBitrate),
		Segments:         len(r.segments),
		SilenceMS:        r.totalSilenceMS(),
		UnknownAudioMS:   r.unknownAudioMS(),
		DuplicateCount:   r.dedupCount(),
		AlignmentErrorMS: r.alignmentErrorMS(),
		DurationMS:       r.durationMS,
		AudioFrames:      r.audioFrames,
		VideoFrames:      r.videoFrames,
	}
	// The actual bitrate is the media rate of the kept artefacts, so removing
	// duplicates changes neither the target nor the measured rate.
	var keptBytes, keptMS int64
	for _, sp := range r.segments {
		if sp.Deduped {
			continue
		}
		keptBytes += sp.Bytes
		keptMS += sp.DurationMS
	}
	if keptMS > 0 {
		q.BitrateActual = keptBytes * 8 * 1000 / keptMS
	}
	if q.BitrateTarget > 0 {
		q.BitrateDeviationPct = float64(q.BitrateActual-q.BitrateTarget) / float64(q.BitrateTarget) * 100
	}
	return q
}

func (r *runner) totalSilenceMS() int64 {
	var t int64
	for _, s := range r.globalSil {
		t += s.DurationMS
	}
	return t
}

func (r *runner) unknownAudioMS() int64 { return r.unknownAudioMSAcc }

func (r *runner) dedupCount() int {
	n := 0
	for _, s := range r.segments {
		if s.Deduped {
			n++
		}
	}
	return n
}

// alignmentErrorMS measures how far the manifest's last committed segment end
// drifts from the last decoded frame that belongs to it. Segment boundaries are
// cut from decoded frame timestamps, so a correct manifest agrees to within a
// frame. On a paused run the committed segments form a clean prefix and the
// error stays zero against the frames of the last closed segment.
func (r *runner) alignmentErrorMS() int64 {
	if len(r.segments) == 0 {
		return 0
	}
	last := r.segments[len(r.segments)-1]
	expected := last.ToUS
	// A segment closed by a keyframe ends one frame after its last picture; an
	// end-of-input segment ends at its last picture. Both are exact, so the
	// expected end is derived from the last frame plus that frame duration.
	if t, ok := r.segmentEndFrameUS[last.Index]; ok {
		expected = t
		if !last.Truncated {
			fps := r.cfg.VideoSpec.FPS
			if fps <= 0 {
				fps = 24
			}
			expected += 1_000_000 / int64(fps)
		}
	}
	diff := last.ToUS - expected
	if diff < 0 {
		diff = -diff
	}
	return diff / 1000
}
