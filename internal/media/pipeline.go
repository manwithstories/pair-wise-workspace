package media

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// PipelineConfig assembles every tunable subsystem parameter.
type PipelineConfig struct {
	WorkDir        string
	QueueLimit     int64 // bytes; defaults to 256 MiB
	Segment        SegmentConfig
	Silence        SilenceConfig
	SlowConsumer   time.Duration // per-item artificial consumer delay
	InterruptAfter int           // commit this many segments then return ErrInterrupt; <=0 disables
}

// ErrInterrupt signals a deliberate, recoverable mid-run interruption. All
// segments committed before it remain durable in the checkpoint.
var ErrInterrupt = NewError(StageStream, KindCanceled,
	"deliberate interruption after N commits")

// SourceInput is one fully in-memory source plus its explicit declarations
// and a flag marking a deliberately truncated/corrupt fixture.
type SourceInput struct {
	Path      string
	Data      []byte
	Declared  TrackDeclSet
	Corrupt   bool
}

// Metrics captures the deterministic and timing assertions surfaced by the
// demo command.
type Metrics struct {
	PeakQueueBytes int64
	Committed      int
	SkippedCorrupt int
	ResumeMs       int64
	BadOffsetDelta int64 // |reported - actual| for the corrupt source
	SourceVerified bool
	OutputSHA      string
	Interrupt      bool
}

// Pipeline runs the full gather → normalize → segment → analyze → cache →
// checkpoint flow and emits a deterministic manifest.
type Pipeline struct {
	cfg      PipelineConfig
	cache    *Cache
	checkpt  *Checkpoint
	queue    *BoundedQueue
	metrics  Metrics
}

// NewPipeline wires the subsystem stores under workDir.
func NewPipeline(cfg PipelineConfig) (*Pipeline, error) {
	if cfg.QueueLimit <= 0 {
		cfg.QueueLimit = 256 * 1024 * 1024
	}
	if cfg.Segment.CutIntervalUs <= 0 {
		cfg.Segment = DefaultSegmentConfig()
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o755); err != nil {
		return nil, WrapError(StageCheckpoint, KindUnrecoverable, "work dir", err)
	}
	cache, err := OpenCache(filepath.Join(cfg.WorkDir, "cache"))
	if err != nil {
		return nil, err
	}
	return &Pipeline{
		cfg:     cfg,
		cache:   cache,
		checkpt: NewCheckpoint(filepath.Join(cfg.WorkDir, "state")),
		queue:   NewBoundedQueue(cfg.QueueLimit),
	}, nil
}

// Run executes the pipeline. On a deliberate interrupt it returns
// ErrInterrupt while keeping every committed segment durable; a later Run
// against the same work dir resumes and only recomputes uncommitted work.
func (p *Pipeline) Run(ctx context.Context, inputs []SourceInput) (*Manifest, *Metrics, error) {
	resumeStart := time.Now()
	state, err := p.loadOrInitState(inputs)
	if err != nil {
		return nil, nil, err
	}
	p.metrics.ResumeMs = time.Since(resumeStart).Milliseconds()

	// Stable processing order guarantees identical output across reruns.
	sort.Slice(inputs, func(i, j int) bool { return inputs[i].Path < inputs[j].Path })

	// Source identity is computed for EVERY raw input — including sources
	// that will later be skipped as corrupt — so a resume checkpoint can be
	// validated against the same input set regardless of planning outcomes.
	allDigests := make([]SourceDigest, 0, len(inputs))
	for _, in := range inputs {
		allDigests = append(allDigests, SourceDigest{
			Path:   in.Path,
			SHA256: CanonicalSourceDigest(in.Path, in.Data, in.Declared),
			Size:   int64(len(in.Data)),
		})
	}
	state.InputDigests = allDigests

	// Phase 1+2: demux, normalize and plan, producing work items and the
	// healthy-source digest table.
	var plans []PlannedSource
	var digests []SourceDigest
	for _, src := range inputs {
		pl, perr := p.planSource(ctx, src)
		if perr != nil {
			// Corrupt container or an illegal declared crop: locate the bad
			// source, record it and skip it, preserving committed work
			// rather than aborting every healthy source.
			if se, ok := AsError(perr); ok && (se.Kind == KindCorrupt || se.Kind == KindInvalidCrop) {
				p.recordCorruption(src, se)
				continue
			}
			return nil, nil, perr
		}
		plans = append(plans, pl)
		digests = append(digests, pl.digest)
	}

	// Phase 3: enqueue all planned segments through the bounded queue.
	go p.enqueueAll(ctx, plans)

	// Phase 4: consume, analyze, fingerprint and commit with checkpointing.
	manifest, err := p.consumeAndCommit(ctx, plans, digests, state)
	if err != nil {
		return manifest, &p.metrics, err
	}
	p.metrics.PeakQueueBytes = p.queue.PeakBytes()
	p.metrics.SourceVerified = true
	return manifest, &p.metrics, nil
}

// loadOrInitState resumes from a verified checkpoint or starts fresh. A
// digest mismatch makes resume unsafe, so it is surfaced as unrecoverable.
func (p *Pipeline) loadOrInitState(inputs []SourceInput) (*CheckpointState, error) {
	have, err := p.checkpt.Load()
	if err != nil {
		return nil, err
	}
	if have == nil {
		return &CheckpointState{SchemaVersion: 1, TimeBaseUs: 1_000_000}, nil
	}
	current := make([]SourceDigest, 0, len(inputs))
	for _, in := range inputs {
		// Identity covers every raw input, even ones later skipped as
		// corrupt, so first-run and resume see the identical digest set.
		current = append(current, SourceDigest{
			Path:   in.Path,
			SHA256: CanonicalSourceDigest(in.Path, in.Data, in.Declared),
			Size:   int64(len(in.Data)),
		})
	}
	if !have.InputsMatch(current) {
		return nil, NewError(StageCheckpoint, KindSourceMismatch,
			"checkpoint inputs differ from current sources; refusing unsafe resume")
	}
	return have, nil
}

// recordCorruption captures the single-byte-accuracy bad offset metric.
func (p *Pipeline) recordCorruption(src SourceInput, se *Error) {
	p.metrics.SkippedCorrupt++
	// A truncation reports the exact first missing byte; the true position
	// is the truncation length, so delta must be 0. Illegal-crop errors
	// carry no byte offset and do not participate in this metric.
	if se.ByteOff < 0 {
		return
	}
	actual := int64(len(src.Data))
	delta := se.ByteOff - actual
	if delta < 0 {
		delta = -delta
	}
	p.metrics.BadOffsetDelta = delta
}

// writeManifest serializes the manifest deterministically and returns its
// sha256 for external verification.
func (p *Pipeline) writeManifest(m *Manifest) (string, error) {
	sort.SliceStable(m.Segments, func(i, j int) bool {
		if m.Segments[i].Source != m.Segments[j].Source {
			return m.Segments[i].Source < m.Segments[j].Source
		}
		if m.Segments[i].Track != m.Segments[j].Track {
			return m.Segments[i].Track < m.Segments[j].Track
		}
		return m.Segments[i].StartUs < m.Segments[j].StartUs
	})
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", WrapError(StageCheckpoint, KindUnrecoverable, "marshal manifest", err)
	}
	out := filepath.Join(p.cfg.WorkDir, "out", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return "", WrapError(StageCheckpoint, KindUnrecoverable, "manifest dir", err)
	}
	tmp := out + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return "", WrapError(StageCheckpoint, KindUnrecoverable, "write manifest", err)
	}
	if err := os.Rename(tmp, out); err != nil {
		return "", WrapError(StageCheckpoint, KindUnrecoverable, "commit manifest", err)
	}
	sum := sha256HexBytes(raw)
	return sum, nil
}

func sha256HexBytes(b []byte) string { return DigestBytes(b) }
