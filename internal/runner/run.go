// Package runner wires the pipeline together: generate or read a bundle,
// parse manifests, verify segments through the bounded stream, align the
// timelines, write the catalog and schedule everything as a DAG.
package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"relayforge/internal/align"
	"relayforge/internal/catalog"
	"relayforge/internal/dag"
	"relayforge/internal/demo"
	"relayforge/internal/flow"
	"relayforge/internal/manifest"
	"relayforge/internal/timebase"
)

// UnrecoverableFaultCode marks a segment whose transient losses exceeded the
// retry budget. It is reported as the blocking cause in the summary.
const UnrecoverableFaultCode = "segment-unrecovered"

// Options configures one relay run.
type Options struct {
	Case       string
	Seed       int64
	Segments   int
	Renditions int
	Queue      int
	Losses     int
	Retries    int
	// WorkDir is the scratch directory for the generated bundle.
	WorkDir string
	// OutDir receives the catalog. Defaults to WorkDir/catalog.
	OutDir string
	// Format selects which manifests build the timeline: hls or dash.
	Format string
	// SlowConsumer adds a per-segment delay in the verify stage.
	SlowConsumer time.Duration
}

// Run executes the pipeline for a case.
func Run(ctx context.Context, opts Options) (*Summary, error) {
	if opts.Format == "" {
		opts.Format = "hls"
	}
	if opts.Format != "hls" && opts.Format != "dash" {
		return nil, timebase.New(timebase.StageArgs, "format-invalid",
			"format must be hls or dash, got %q", opts.Format)
	}
	if opts.WorkDir == "" {
		return nil, timebase.New(timebase.StageArgs, "workdir-empty", "working directory is required")
	}
	if opts.Retries < 0 {
		return nil, timebase.New(timebase.StageArgs, "retries-invalid",
			"retries must be >= 0, got %d", opts.Retries)
	}
	workAbs, err := filepath.Abs(opts.WorkDir)
	if err != nil {
		return nil, timebase.Wrap(err, timebase.StageInput, "workdir-invalid", "resolve work dir")
	}
	if opts.OutDir == "" {
		opts.OutDir = filepath.Join(workAbs, "catalog")
	}
	spec, err := buildSpec(opts)
	if err != nil {
		return nil, err
	}
	bundleDir := filepath.Join(workAbs, "bundle")
	for _, dir := range []string{bundleDir, opts.OutDir} {
		if err := os.RemoveAll(dir); err != nil {
			return nil, timebase.Wrap(err, timebase.StageInput, "clean", "clear %s", dir)
		}
	}
	bundle, err := demo.Generate(bundleDir, spec)
	if err != nil {
		return nil, err
	}
	return newPipeline(opts, spec, bundle).execute(ctx)
}

// buildSpec overlays CLI values onto the per-case defaults.
func buildSpec(opts Options) (demo.Spec, error) {
	c := demo.Case(opts.Case)
	if c == "" {
		c = demo.CaseClean
	}
	ds := demo.DefaultSpec(c)
	s := demo.Spec{
		Case:       c,
		Seed:       opts.Seed,
		Segments:   opts.Segments,
		Renditions: opts.Renditions,
		Queue:      opts.Queue,
		Losses:     opts.Losses,
		Retries:    ds.Retries,
	}
	if c == demo.CaseRecover {
		if s.Losses == 0 {
			s.Losses = ds.Losses
		}
		if opts.Retries > 0 {
			s.Retries = opts.Retries
		}
	} else if opts.Retries > 0 {
		s.Retries = opts.Retries
	}
	return s.Normalized()
}

type pipeline struct {
	opts   Options
	spec   demo.Spec
	bundle *demo.Bundle

	mu       sync.Mutex
	stageDur map[string]time.Duration

	// Filled by nodes and read by later nodes plus the summary.
	renditions []manifest.Rendition
	verifyRes  *flow.VerifyResult
	alignRes   *align.Result
	writeRes   *catalog.Bundle
	faults     []string
	// failedURIs maps segment URIs that verification could not read; they
	// become explicit empty slots, never silent successes.
	failedURIs map[string]bool
	// injected mirrors the demo fixture's deliberate faults for reporting.
	injected []string
}

func newPipeline(opts Options, spec demo.Spec, b *demo.Bundle) *pipeline {
	p := &pipeline{
		opts: opts, spec: spec, bundle: b,
		stageDur:   map[string]time.Duration{},
		failedURIs: map[string]bool{},
	}
	if b != nil {
		for _, f := range b.Corrupt {
			p.injected = append(p.injected, fmt.Sprintf("%s track=%s rendition=%s segment=%d: %s",
				f.Code, f.Track, f.Rendition, f.Segment, f.Detail))
		}
	}
	return p
}

func (p *pipeline) execute(ctx context.Context) (*Summary, error) {
	slow := p.opts.SlowConsumer
	if slow == 0 && p.spec.Case == demo.CaseCorrupt {
		// Make the slow consumer real: the producer must block on the queue.
		slow = 2 * time.Millisecond
	}
	nodes := p.nodes(slow, manifest.DefaultLimits(), p.lossFunction())
	engine, err := dag.NewEngine(nodes)
	if err != nil {
		return nil, err
	}
	_, runErr := engine.Run(ctx)
	engine.ResetStats()
	// Second identical run: every node reuses its memo and the root digest is
	// unchanged, which is the idempotency acceptance check.
	second, secondErr := engine.Run(ctx)
	if secondErr != nil {
		if runErr != nil {
			return nil, runErr
		}
		return nil, secondErr
	}
	if runErr == nil && second.Stats.Reused != len(nodes) {
		return nil, timebase.New(timebase.StageDAG, "not-idempotent",
			"second run reused %d of %d nodes", second.Stats.Reused, len(nodes))
	}
	return p.summary(runErr, second), nil
}

func (p *pipeline) nodes(slow time.Duration, limits manifest.Limits, lossFn func(flow.SegmentTask, int) error) []*dag.Node {
	entry := p.bundle.EntryHLS
	if p.opts.Format == "dash" {
		entry = p.bundle.EntryDASH
	}
	// The parse and verify idempotency keys are content digests of their real
	// inputs, not just paths: a changed manifest or segment set must force
	// re-execution instead of reusing a stale result.
	manifestDigest, err := p.manifestInputDigest()
	if err != nil {
		manifestDigest = "unreadable"
	}
	segmentDigest := p.segmentInputDigest()
	return []*dag.Node{
		{
			ID: "parse", Spec: p.opts.Format + ":" + entry + ":" + manifestDigest, Retries: 1,
			Run: func(_ context.Context, _ dag.Inputs) (dag.Result, error) {
				defer p.clock("parse")()
				rends, warnings, err := p.parseAll(limits)
				if err != nil {
					// Only I/O failures are worth retrying; a malformed
					// manifest will fail identically on every attempt.
					if isIOFault(err) {
						return dag.Result{}, dag.Transient(err)
					}
					return dag.Result{}, err
				}
				p.renditions = rends
				for _, w := range warnings {
					p.faults = append(p.faults, w.Error())
				}
				return dag.Result{Digest: dag.DigestOf("parse", p.opts.Format, nil,
					fmt.Sprintf("renditions=%d warnings=%d", len(rends), len(warnings)))}, nil
			},
		},
		{
			ID: "verify", Spec: fmt.Sprintf("queue=%d retries=%d tasks=%s", p.spec.Queue, p.spec.Retries, segmentDigest), Retries: 1,
			Run: func(_ context.Context, _ dag.Inputs) (dag.Result, error) {
				defer p.clock("verify")()
				res, err := flow.VerifySegments(p.tasksWithSlow(slow), flow.VerifyOptions{
					Queue: p.spec.Queue, Consumers: 2, Retries: p.spec.Retries, Loss: lossFn,
				})
				if err != nil {
					return dag.Result{}, dag.Transient(err)
				}
				p.verifyRes = res
				p.recordVerifyFaults(res)
				return dag.Result{Digest: dag.DigestOf("verify", fmt.Sprint(p.spec.Queue), nil,
					fmt.Sprintf("verified=%d failed=%d peak=%d", res.Verified, res.Failed, res.Stats.Peak))}, nil
			},
		},
		{
			ID: "align", Deps: []string{"parse", "verify"}, Spec: p.opts.Format + ":tol=2ms", Retries: 0,
			Run: func(_ context.Context, in dag.Inputs) (dag.Result, error) {
				defer p.clock("align")()
				rends := markUnverified(p.renditions, p.failedURIs)
				res, err := align.Match(rends, align.Options{})
				if err != nil {
					return dag.Result{}, err
				}
				p.alignRes = res
				for _, f := range res.Faults {
					p.faults = append(p.faults, f.Error())
				}
				return dag.Result{Digest: dag.DigestOf("align", p.opts.Format,
					map[string]string{"parse": in["parse"].Digest, "verify": in["verify"].Digest},
					fmt.Sprintf("groups=%d aligned=%d max_skew=%d", len(res.Groups), res.Aligned, res.MaxSkew))}, nil
			},
		},
		{
			ID: "probe", Deps: []string{"align"}, Spec: "side-manifests", Retries: 0,
			Run: func(_ context.Context, in dag.Inputs) (dag.Result, error) {
				defer p.clock("probe")()
				n, err := p.probeSideManifests()
				if err != nil {
					return dag.Result{}, err
				}
				return dag.Result{Digest: dag.DigestOf("probe", "side-manifests",
					map[string]string{"align": in["align"].Digest}, fmt.Sprintf("faults=%d", n))}, nil
			},
		},
		{
			ID: "write", Deps: []string{"align", "probe"}, Spec: "catalog", Retries: 1,
			Run: func(_ context.Context, in dag.Inputs) (dag.Result, error) {
				defer p.clock("write")()
				res, err := catalog.Write(p.alignRes, catalog.Options{
					Root:          p.opts.OutDir,
					GapPrefix:     "gap",
					SegmentPrefix: segmentPrefix(p.opts.OutDir, p.bundle.Root),
				})
				if err != nil {
					return dag.Result{}, dag.Transient(err)
				}
				p.writeRes = res
				return dag.Result{Digest: dag.DigestOf("write", "catalog",
					map[string]string{"align": in["align"].Digest}, res.Digest)}, nil
			},
		},
	}
}

// isIOFault reports whether err is a local read problem that a retry may
// resolve. Structural parse faults are not retryable.
func isIOFault(err error) bool {
	var f *timebase.Fault
	if !errors.As(err, &f) {
		return false
	}
	switch f.Code {
	case "file-open", "file-read", "file-missing":
		return true
	}
	return strings.HasPrefix(f.Code, "file-")
}

// manifestInputDigest hashes every manifest file the parse stage can read.
// File names and bytes are both folded in, so renaming or editing a playlist
// changes the parse idempotency key.
func (p *pipeline) manifestInputDigest() (string, error) {
	var files []string
	for _, dir := range []string{"hls", "dash"} {
		abs := filepath.Join(p.bundle.Root, dir)
		entries, err := os.ReadDir(abs)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", err
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasSuffix(name, ".m3u8") || strings.HasSuffix(name, ".mpd") {
				files = append(files, filepath.ToSlash(filepath.Join(dir, name)))
			}
		}
	}
	sort.Strings(files)
	h := sha256.New()
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(p.bundle.Root, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", rel, len(data))
		h.Write(data)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// segmentInputDigest hashes the task set (rendition, number, URI, size). The
// segment bytes themselves are the verification output, so hashing them here
// would run the check twice.
func (p *pipeline) segmentInputDigest() string {
	h := sha256.New()
	for _, task := range p.bundle.Tasks {
		size := int64(-1)
		if st, err := os.Stat(task.Abs); err == nil {
			size = st.Size()
		}
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00%s\x00%d\x00", task.Rendition, task.Track, task.Number, task.URI, size)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// recordVerifyFaults turns verification failures into reported faults and
// empty-slot markers. An unrecoverable loss is quarantined, never fatal to the
// whole run, so the rest of the catalog is still delivered.
func (p *pipeline) recordVerifyFaults(res *flow.VerifyResult) {
	for _, o := range res.Outcomes {
		if o.OK {
			continue
		}
		p.failedURIs[o.Task.URI] = true
	}
	for _, f := range res.Faults {
		p.faults = append(p.faults, f.Error())
	}
	unrecovered := 0
	for _, f := range res.Faults {
		if f.Code == UnrecoverableFaultCode {
			unrecovered++
		}
	}
	if unrecovered > 0 {
		p.faults = append(p.faults, timebase.New(timebase.StageFlow,
			"loss-unrecoverable", "%d segment(s) still unreadable after %d attempts",
			unrecovered, p.spec.Retries+1).Error())
	}
}

// clock records the duration of one stage. Runs are in-process, so this
// measures processing cost after first-run caches are warm.
func (p *pipeline) clock(stage string) func() {
	start := time.Now()
	return func() {
		p.mu.Lock()
		p.stageDur[stage] = time.Since(start)
		p.mu.Unlock()
	}
}

// stageDurations returns one sample per completed stage, in stable order.
func (p *pipeline) stageDurations() []time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	stages := []string{"parse", "verify", "align", "probe", "write"}
	out := make([]time.Duration, 0, len(stages))
	for _, s := range stages {
		if d, ok := p.stageDur[s]; ok {
			out = append(out, d)
		}
	}
	return out
}

func (p *pipeline) parseAll(limits manifest.Limits) ([]manifest.Rendition, []*timebase.Fault, error) {
	if p.opts.Format == "dash" {
		return manifest.ParseDASHFile(p.bundle.Root, p.bundle.EntryDASH, limits)
	}
	res, err := manifest.ParseHLSFile(p.bundle.Root, p.bundle.EntryHLS, manifest.HLSOptions{Limits: limits})
	if err != nil {
		return nil, nil, err
	}
	return res.Renditions, res.Warnings, nil
}

func (p *pipeline) tasksWithSlow(slow time.Duration) []flow.SegmentTask {
	tasks := append([]flow.SegmentTask(nil), p.bundle.Tasks...)
	if slow > 0 {
		for i := range tasks {
			tasks[i].Slow = slow
		}
	}
	return tasks
}

func (p *pipeline) lossFunction() func(flow.SegmentTask, int) error {
	if len(p.bundle.LossSchedule) == 0 {
		return nil
	}
	return func(task flow.SegmentTask, attempt int) error {
		if attempt < p.bundle.LossSchedule[task.URI] {
			return fmt.Errorf("simulated transient loss on attempt %d", attempt+1)
		}
		return nil
	}
}

// probeSideManifests validates the intentionally broken manifests that ship
// with the corrupt case. Each is expected to fail; a parse success would mean
// the fixture no longer exercises the rejection path. Results are reported as
// faults, never as failures of the run.
func (p *pipeline) probeSideManifests() (int, error) {
	n := 0
	for _, rel := range p.bundle.SideFiles {
		var err error
		switch {
		case strings.HasSuffix(rel, ".mpd"):
			var warnings []*timebase.Fault
			_, warnings, err = manifest.ParseDASHFile(p.bundle.Root, rel, manifest.DefaultLimits())
			for _, w := range warnings {
				p.faults = append(p.faults, w.Error())
			}
		case strings.HasSuffix(rel, ".m3u8"):
			_, err = manifest.ParseHLSFile(p.bundle.Root, rel, manifest.HLSOptions{
				Limits: manifest.DefaultLimits(),
				// A side playlist is a media playlist, not a master.
				DefaultRenditionID: strings.TrimSuffix(strings.TrimPrefix(rel, "hls/"), ".m3u8"),
			})
		default:
			continue
		}
		if err == nil {
			return n, timebase.New(timebase.StageInput, "side-manifest-accepted",
				"%s: broken fixture unexpectedly parsed; the rejection path is untested", rel)
		}
		p.faults = append(p.faults, err.Error())
		n++
	}
	for _, rel := range p.bundle.BoundaryFiles {
		if err := p.probeBoundary(rel); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// probeBoundary parses an inexact-timebase MPD and asserts two properties:
//  1. every segment start equals exact per-timestamp rounding (no accumulated
//     error across the timeline), and
//  2. the residual drift against the nominal 6.006 s grid is measured and
//     reported, never silently normalized away.
func (p *pipeline) probeBoundary(rel string) error {
	rends, _, err := manifest.ParseDASHFile(p.bundle.Root, rel, manifest.DefaultLimits())
	if err != nil {
		return timebase.Wrap(err, timebase.StageInput, "boundary-manifest-rejected",
			"%s: boundary fixture must parse", rel)
	}
	if len(rends) == 0 || len(rends[0].Segments) == 0 {
		return timebase.New(timebase.StageInput, "boundary-empty", "%s: no segments parsed", rel)
	}
	segs := rends[0].Segments
	var maxDrift timebase.Duration
	nominal := timebase.Instant(0)
	const ticks, timescale = int64(180182), int64(30000)
	for i, seg := range segs {
		// Exact rounding of k*ticks at the declared timescale.
		want, err := timebase.FromTicks(int64(i)*ticks, timescale)
		if err != nil {
			return err
		}
		if seg.Start != timebase.Instant(want) {
			return timebase.New(timebase.StageInput, "boundary-accumulation",
				"%s: slot %d start %d ns, exact rounding gives %d ns; error accumulated",
				rel, i, int64(seg.Start), int64(want))
		}
		if drift := timebase.Abs(seg.Start - nominal); drift > maxDrift {
			maxDrift = drift
		}
		nominal += timebase.Instant(demo.SegmentDuration)
	}
	p.faults = append(p.faults, timebase.New(timebase.StageInput, "dash-non-integer-timescale",
		"%s: %d slots on a %d Hz timeline; starts follow exact rounding, residual drift vs 6.006s grid reaches %s",
		rel, len(segs), timescale, maxDrift).Error())
	return nil
}

// markUnverified turns segments whose bytes could not be read into explicit
// empty slots, copying the rendition so parser-owned data is not mutated.
func markUnverified(rends []manifest.Rendition, failed map[string]bool) []manifest.Rendition {
	if len(failed) == 0 {
		return rends
	}
	out := make([]manifest.Rendition, len(rends))
	for i, r := range rends {
		segs := make([]manifest.Segment, len(r.Segments))
		copy(segs, r.Segments)
		for j := range segs {
			if failed[segs[j].URI] {
				segs[j].Missing = true
			}
		}
		r.Segments = segs
		out[i] = r
	}
	return out
}

// segmentPrefix makes catalog media playlists point back at the bundle's
// segment tree. Both paths are absolute; media playlists live in out/media.
func segmentPrefix(outDir, bundleRoot string) string {
	rel, err := filepath.Rel(filepath.Join(outDir, "media"), bundleRoot)
	if err != nil {
		return "../../"
	}
	return filepath.ToSlash(rel) + "/"
}
