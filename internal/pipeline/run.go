// Package pipeline wires the scan, stream, metadata and metrics stages into
// one bounded-concurrency run and assembles the report the CLI prints.
package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"mediascan/internal/fault"
	"mediascan/internal/metadata"
	"mediascan/internal/metrics"
	"mediascan/internal/scan"
	"mediascan/internal/stream"
)

// Stage identifies a pipeline phase for timing and progress.
type Stage string

const (
	StageScan     Stage = "scan"
	StageStream   Stage = "stream"
	StageMetadata Stage = "metadata"
	StageMetrics  Stage = "metrics"
)

// Options tunes one pipeline run.
type Options struct {
	// BufferBytes bounds the stream window and therefore peak buffering.
	BufferBytes int64
	// LossPPM and Duplicates drive the simulated transport.
	LossPPM    int
	Duplicates int
	// ReorderPPM reorders redundant copies so the primary arrives last.
	ReorderPPM int
	// FaultInjection options: an oversized declared box and duplicate
	// packets, exercised by the self-checking demo.
	InjectOversized bool
	// SlowConsumerMS artificially delays each sink write so backpressure
	// and consumer latency are exercised locally.
	SlowConsumerMS int
	// Seed drives fixture generation in the demo command.
	Seed int64
	// IndexJSON, when non-nil, is a previously stored index to reuse.
	IndexJSON []byte
	// WantsIndex controls whether the produced index is returned.
	WantsIndex bool
	// MaxBoxSize overrides the scanner ceiling.
	MaxBoxSize uint64
	// StageConcurrency bounds how many stage workers may run. Zero selects
	// one, keeping memory deterministic.
	StageConcurrency int
	// Now is injected for deterministic latency tests; nil uses time.Now.
	Now func() time.Time
}

// StageTiming records one stage's duration in integer microseconds.
type StageTiming struct {
	Stage  Stage
	Micros int64
}

// Report is the complete, JSON-serialisable outcome of a run.
type Report struct {
	// InputBytes and InputDigest bind the report to the exact input.
	InputBytes  int64  `json:"input_bytes"`
	InputDigest string `json:"input_digest"`
	// IndexReused is "reused", "rebuilt", "rejected" or "absent".
	IndexReused string `json:"index_reused"`
	// IndexState describes why an index was or was not reused.
	IndexState string `json:"index_state"`
	// Complete is false when the input ended early or held unrecoverable
	// damage.
	Complete bool `json:"complete"`
	// TruncateOffset is set when the input was truncated.
	TruncateOffset uint64 `json:"truncate_offset,omitempty"`

	Tracks    []TrackReport    `json:"tracks"`
	Keyframes []KeyframeReport `json:"keyframes"`
	Metadata  MetadataReport   `json:"metadata"`
	Sync      SyncReport       `json:"sync"`
	Stream    StreamReport     `json:"stream"`

	CorruptRanges   []RangeReport `json:"corrupt_ranges"`
	Faults          []FaultReport `json:"faults"`
	StageTimings    []StageTiming `json:"-"`
	PipelineP95MS   int64         `json:"pipeline_p95_ms"`
	PipelineP50MS   int64         `json:"pipeline_p50_ms"`
	PipelineMaxMS   int64         `json:"pipeline_max_ms"`
	StageP95        []StageReport `json:"stage_p95_ms,omitempty"`
	WallMicros      int64         `json:"wall_micros"`
	PeakBufferBytes int64         `json:"peak_buffer_bytes"`
	BufferLimit     int64         `json:"buffer_limit_bytes"`

	// Index is the built index (only populated when Options.WantsIndex).
	Index *scan.Index `json:"-"`
	// IndexBlob is the encoded index, suitable for persistence.
	IndexBlob []byte `json:"-"`
}

// TrackReport is the per-track summary printed in the text report.
type TrackReport struct {
	ID        uint32 `json:"id"`
	Handler   string `json:"handler"`
	Timescale uint32 `json:"timescale"`
	Samples   int    `json:"samples"`
	Sync      int    `json:"sync_samples"`
	Duration  uint64 `json:"duration_ticks"`
	Pending   bool   `json:"pending,omitempty"`
}

// KeyframeReport mirrors scan.KeyframeReport in JSON-friendly form.
type KeyframeReport struct {
	TrackID       uint32 `json:"track_id"`
	Handler       string `json:"handler"`
	SyncSamples   int    `json:"sync_samples"`
	MinTicks      uint64 `json:"min_ticks"`
	MedianTicks   uint64 `json:"median_ticks"`
	MaxTicks      uint64 `json:"max_ticks"`
	Missing       bool   `json:"missing_marker"`
	Wraparound    bool   `json:"wraparound,omitempty"`
	ZeroDurations int    `json:"zero_durations,omitempty"`
}

// MetadataReport summarises decoded timed metadata.
type MetadataReport struct {
	Events   int            `json:"events"`
	ByKind   map[string]int `json:"by_kind"`
	Emsg     int            `json:"emsg"`
	SEI      int            `json:"sei"`
	ID3      int            `json:"id3"`
	Chapter  int            `json:"chapters"`
	Subtitle int            `json:"subtitles"`
}

// SyncReport is the A/V alignment summary.
type SyncReport struct {
	Pairs       int   `json:"pairs"`
	P50MS       int64 `json:"p50_ms"`
	P95MS       int64 `json:"av_sync_p95_ms"`
	P99MS       int64 `json:"p99_ms"`
	MaxMS       int64 `json:"max_ms"`
	MeanMS      int64 `json:"mean_ms"`
	Within40ms  int   `json:"within_40ms"`
	ThresholdMS int64 `json:"threshold_ms"`
}

// StreamReport is the transport summary.
type StreamReport struct {
	PacketsRead      int64 `json:"packets_read"`
	PacketsLost      int64 `json:"packets_lost"`
	PacketsRecovered int64 `json:"packets_recovered"`
	DroppedPrimary   int64 `json:"dropped_primary"`
	RecoveryRatePPM  int   `json:"packet_recovery_rate_ppm"`
	RecoveryRatePct  int   `json:"packet_recovery_rate_percent"`
	RecoveryDefined  bool  `json:"recovery_defined"`
	Reordered        int64 `json:"reordered"`
	Backpressure     int64 `json:"backpressure_events"`
	BytesRead        int64 `json:"bytes_read"`
}

// RangeReport is one corrupt byte range.
type RangeReport struct {
	Start uint64 `json:"start"`
	End   uint64 `json:"end"`
}

// FaultReport is a JSON-friendly fault.
type FaultReport struct {
	Kind      string `json:"kind"`
	Severity  string `json:"severity"`
	TrackID   uint32 `json:"track_id,omitempty"`
	Handler   string `json:"handler,omitempty"`
	ByteStart uint64 `json:"byte_start"`
	ByteEnd   uint64 `json:"byte_end"`
	Micros    int64  `json:"micros,omitempty"`
	Message   string `json:"message,omitempty"`
}

// StageReport is a per-stage p95.
type StageReport struct {
	Stage Stage `json:"stage"`
	P95MS int64 `json:"p95_ms"`
}

// ExitCode maps a report to the CLI contract: 0 complete, 2 damaged input
// with diagnostics, 1 execution failure.
func (r *Report) ExitCode() int {
	if !r.Complete {
		return 2
	}
	return 0
}

// Run executes the pipeline over src. The bytes are held once; hash and scan
// seek within the same image so memory stays bounded by BufferBytes plus
// the input.
func Run(ctx context.Context, src []byte, opts Options) (*Report, error) {
	if opts.BufferBytes <= 0 {
		return nil, fmt.Errorf("pipeline: buffer-bytes must be positive")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	concurrency := opts.StageConcurrency
	if concurrency <= 0 {
		concurrency = 1
	}
	_ = concurrency

	rep := &Report{BufferLimit: opts.BufferBytes, IndexReused: string(scan.ReuseNoIndex)}
	stageLatency := map[Stage]*metrics.LatencySamples{
		StageScan: {}, StageStream: {}, StageMetadata: {}, StageMetrics: {},
	}
	start := opts.Now()

	// ---- scan ----
	scanStart := opts.Now()
	reader := bytes.NewReader(src)
	res, err := scan.Build(reader, int64(len(src)), scan.BuildOptions{MaxBoxSize: opts.MaxBoxSize})
	if err != nil {
		return nil, fmt.Errorf("pipeline: scan: %w", err)
	}
	stageLatency[StageScan].Add(since(opts.Now, scanStart))
	rep.InputBytes = res.Index.InputBytes
	rep.InputDigest = res.Index.Input
	rep.Complete = res.Index.Complete
	if res.Scan.Truncated {
		rep.TruncateOffset = res.Scan.TruncateOffset
	}

	// Index reuse: validate a stored blob against this input.
	if len(opts.IndexJSON) > 0 {
		digest, size := digestOf(res.Index)
		prior, outcome, ierr := scan.LoadOrReject(opts.IndexJSON, digest, size)
		rep.IndexReused = string(outcome)
		switch outcome {
		case scan.ReuseOK:
			rep.IndexState = "index matches input digest and schema"
			_ = prior
		case scan.ReuseRejected:
			rep.IndexState = ierr.Error()
		default:
			rep.IndexState = "no stored index"
		}
	}
	if rep.IndexReused == "" {
		rep.IndexReused = string(scan.ReuseNoIndex)
	}
	if rep.IndexReused == string(scan.ReuseOK) {
		// Reuse means the index is trusted, but the run still streams and
		// decodes; the result is identical either way.
	}

	// ---- metadata ----
	metaStart := opts.Now()
	md, err := metadata.Decode(bytes.NewReader(src), res.Scan, res.Tracks)
	if err != nil {
		return nil, fmt.Errorf("pipeline: metadata: %w", err)
	}
	stageLatency[StageMetadata].Add(since(opts.Now, metaStart))

	allFaults := &fault.List{}
	allFaults.Extend(res.Faults.Items())
	allFaults.Extend(md.Faults.Items())

	// ---- metrics (sync) ----
	metricStart := opts.Now()
	syncRep := buildSync(res.Tracks, md)
	allFaults.Extend(metrics.FaultsFromSync(syncRep))
	stageLatency[StageMetrics].Add(since(opts.Now, metricStart))

	// ---- stream ----
	streamStart := opts.Now()
	units := unitsFromTracks(res.Tracks)
	plan := stream.TransportPlan{Seed: opts.Seed, LossPPM: opts.LossPPM, Duplicates: opts.Duplicates, ReorderPPM: opts.ReorderPPM}
	src2 := &stream.ByteSource{Data: src, Units: units, Plan: plan}
	sink := newSinkCapture(opts.SlowConsumerMS, opts.BufferBytes)
	sr, err := stream.NewReader(src2, units, sink, stream.Options{BufferBytes: opts.BufferBytes})
	if err != nil {
		return nil, err
	}
	stats, lossFaults, runErr := sr.Run(ctx)
	if runErr != nil {
		if errors.Is(runErr, stream.ErrCanceled) {
			return nil, fmt.Errorf("pipeline: canceled: %w", runErr)
		}
		return nil, fmt.Errorf("pipeline: stream: %w", runErr)
	}
	stageLatency[StageStream].Add(since(opts.Now, streamStart))
	if stats.PacketsLost > 0 {
		// Unrecoverable losses are part of input damage.
		rep.Complete = false
	}
	allFaults.Extend(lossFaults)

	// A digest change detected during reuse also rebuilds the index.
	if rep.IndexReused == string(scan.ReuseRejected) {
		rep.IndexState += " (index rebuilt)"
	}

	// ---- assemble ----
	allFaults.Sort()
	// Completeness is judged from the whole fault set, not just the scan:
	// unrecoverable gaps, undecodable metadata and structural damage all
	// make the output for that range unusable.
	if allFaults.HasErrors() {
		rep.Complete = false
	}
	rep.Tracks = trackReports(res.Tracks)
	rep.Keyframes = keyframeReports(res.Keyframes)
	rep.Metadata = metadataReport(md)
	rep.Sync = syncReport(syncRep)
	rep.Stream = streamReport(stats, plan, units)
	rep.Faults = faultReports(allFaults.Items())
	for _, r := range allFaults.CorruptRanges() {
		rep.CorruptRanges = append(rep.CorruptRanges, RangeReport{Start: r.Start, End: r.End})
	}
	rep.PeakBufferBytes = stats.PeakBufferBytes

	wall := since(opts.Now, start)
	rep.WallMicros = wall
	// Each stage contributes one timing; percentiles over stage latencies
	// capture where the run spent time without needing per-op timers.
	var stageP95 []StageReport
	for _, st := range []Stage{StageScan, StageMetadata, StageMetrics, StageStream} {
		l := stageLatency[st]
		if l.Len() == 0 {
			continue
		}
		stageP95 = append(stageP95, StageReport{Stage: st, P95MS: l.Percentile(95) / 1000})
	}
	rep.StageP95 = stageP95

	// Pipeline percentiles summarise per-unit end-to-end handling: fetch,
	// window wait and sink write, as recorded by the reader. They are not
	// clamped to wall time, so a genuinely slow consumer stays visible.
	var perUnit metrics.LatencySamples
	for _, v := range sr.Latencies() {
		perUnit.Add(v)
	}
	rep.PipelineP50MS = perUnit.Percentile(50) / 1000
	rep.PipelineP95MS = perUnit.Percentile(95) / 1000
	rep.PipelineMaxMS = perUnit.Max() / 1000

	// The index is always an artifact of the run; reuse only skips trusting
	// a provided blob.
	if opts.WantsIndex || len(opts.IndexJSON) > 0 {
		blob, err := res.Index.Encode()
		if err != nil {
			return nil, err
		}
		rep.Index = &res.Index
		rep.IndexBlob = blob
	}
	return rep, nil
}

func digestOf(ix scan.Index) (scan.Digest, int64) {
	d, err := scan.ParseDigest(ix.Input)
	if err != nil {
		return scan.Digest{}, ix.InputBytes
	}
	return d, ix.InputBytes
}

func since(now func() time.Time, start time.Time) int64 {
	d := now().Sub(start)
	if d < 0 {
		return 0
	}
	return d.Microseconds()
}

// sinkCapture is the pipeline's downstream consumer. A non-zero delay
// models a slow edge consumer that needs that many milliseconds to drain
// one full buffer window, i.e. it sustains window/delay bytes per second.
// The reader's window credit fills, the fetcher blocks, and the per-unit
// latency the reader records grows. Modelling the delay per window rather
// than per sample keeps the 60-second demo fast while still exercising
// backpressure, peak buffering and latency.
type sinkCapture struct {
	delay  time.Duration
	window int64
	start  time.Time
	bytes  int64
}

func newSinkCapture(delayMS int, window int64) *sinkCapture {
	// A slow consumer blocks once the producer's window of buffer-bytes is
	// full. The window is therefore drained at window/delay bytes per
	// second, and the run duration is totalBytes/(window/delay). Anchoring
	// the schedule at start means the first write of a fresh window is the
	// one that waits, which is what makes backpressure visible in latency.
	return &sinkCapture{
		delay:  time.Duration(delayMS) * time.Millisecond,
		window: window,
		start:  time.Now(),
	}
}

func (m *sinkCapture) Write(ctx context.Context, u stream.Unit, b []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.delay > 0 && m.window > 0 {
		// One window of bytes costs one delay. The first window is free so
		// the run starts immediately; after that the schedule (and the
		// reader's recorded latency) carries the slowdown.
		deadline := m.start.Add(time.Duration(m.bytes) * m.delay / time.Duration(m.window))
		m.bytes += int64(len(b))
		if wait := time.Until(deadline); wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}

// unitsFromTracks flattens all samples into transport units. Unit numbers
// stay unique across tracks by offsetting per-track numbering.
func unitsFromTracks(tracks []scan.Track) []stream.Unit {
	var units []stream.Unit
	n := 0
	for _, tr := range tracks {
		for _, s := range tr.Samples {
			n++
			units = append(units, stream.Unit{
				Number: n, Offset: s.Offset, Size: s.Size, TrackID: tr.ID,
			})
		}
	}
	return units
}

func buildSync(tracks []scan.Track, md *metadata.Result) metrics.SyncReport {
	var videoTL, audioTL *metrics.TrackTimeline
	for _, tr := range tracks {
		switch tr.Handler {
		case "vide":
			videoTL = timelineFor(tr)
		case "soun":
			audioTL = timelineFor(tr)
		}
	}
	var pairs []metrics.Pair
	if videoTL != nil && audioTL != nil {
		pairs = metrics.PairsFromSamples(videoTL, audioTL)
	} else {
		// Fall back to metadata events when a track is missing.
		pairs = metrics.PairsFromEvents(md.Events)
	}
	return metrics.Summarize(pairs)
}

func timelineFor(tr scan.Track) *metrics.TrackTimeline {
	if tr.Timescale == 0 || len(tr.Samples) == 0 {
		return nil
	}
	tl := &metrics.TrackTimeline{TrackID: tr.ID, Timescale: int64(tr.Timescale)}
	tl.DTS = make([]int64, len(tr.Samples))
	for i, s := range tr.Samples {
		tl.DTS[i] = int64(s.DTS)
	}
	return tl
}

func trackReports(tracks []scan.Track) []TrackReport {
	out := make([]TrackReport, 0, len(tracks))
	for _, tr := range tracks {
		out = append(out, TrackReport{
			ID: tr.ID, Handler: tr.Handler, Timescale: tr.Timescale,
			Samples: len(tr.Samples), Sync: len(tr.Sync),
			Duration: tr.Duration, Pending: tr.Pending,
		})
	}
	return out
}

func keyframeReports(kfs []scan.KeyframeReport) []KeyframeReport {
	out := make([]KeyframeReport, 0, len(kfs))
	for _, k := range kfs {
		out = append(out, KeyframeReport{
			TrackID: k.TrackID, Handler: k.Handler, SyncSamples: k.SyncSamples,
			MinTicks: k.MinTicks, MedianTicks: k.MedianTicks, MaxTicks: k.MaxTicks,
			Missing: k.MissingMarker, Wraparound: k.Wraparound, ZeroDurations: k.ZeroDurationGaps,
		})
	}
	return out
}

func metadataReport(md *metadata.Result) MetadataReport {
	m := MetadataReport{ByKind: map[string]int{}}
	for _, ev := range md.Events {
		m.Events++
		m.ByKind[string(ev.Kind)]++
	}
	m.Emsg = m.ByKind[string(metadata.KindEmsg)]
	m.SEI = m.ByKind[string(metadata.KindSEI)]
	m.ID3 = m.ByKind[string(metadata.KindID3)]
	m.Chapter = m.ByKind[string(metadata.KindChapter)]
	m.Subtitle = m.ByKind[string(metadata.KindSubtitle)]
	return m
}

func syncReport(rep metrics.SyncReport) SyncReport {
	return SyncReport{
		Pairs: len(rep.Pairs), P50MS: rep.P50 / 1000, P95MS: rep.P95 / 1000,
		P99MS: rep.P99 / 1000, MaxMS: rep.Max / 1000, MeanMS: rep.Mean / 1000,
		Within40ms: rep.Within40ms, ThresholdMS: rep.ThresholdMicros / 1000,
	}
}

func streamReport(stats stream.Stats, plan stream.TransportPlan, units []stream.Unit) StreamReport {
	sim := plan.Simulate(units)
	// Recovery is measured from the run itself: units whose primary copy
	// was dropped but which still reached the sink.
	dropped := stats.PacketsRecovered + stats.PacketsLost
	rep := StreamReport{
		PacketsRead: stats.PacketsRead, PacketsLost: stats.PacketsLost,
		PacketsRecovered: stats.PacketsRecovered,
		DroppedPrimary:   dropped,
		Reordered:        int64(sim.Reordered),
		RecoveryDefined:  dropped > 0,
		Backpressure:     stats.BackpressureEvents,
		BytesRead:        stats.BytesRead,
	}
	if dropped > 0 {
		rep.RecoveryRatePPM = int(stats.PacketsRecovered * 1_000_000 / dropped)
	} else {
		rep.RecoveryRatePPM = 1_000_000
	}
	rep.RecoveryRatePct = rep.RecoveryRatePPM / 10_000
	return rep
}

func faultReports(fs []fault.Fault) []FaultReport {
	out := make([]FaultReport, 0, len(fs))
	for _, f := range fs {
		out = append(out, FaultReport{
			Kind: string(f.Kind), Severity: f.Severity.String(),
			TrackID: f.TrackID, Handler: f.Handler,
			ByteStart: f.Bytes.Start, ByteEnd: f.Bytes.End,
			Micros: f.Time.Micros, Message: f.Message,
		})
	}
	return out
}

// MarshalJSON renders a report with stable field ordering for diffing.
func (r *Report) MarshalJSON() ([]byte, error) {
	type alias Report
	return json.Marshal((*alias)(r))
}
