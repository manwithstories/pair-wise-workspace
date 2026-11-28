package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"relay/internal/clock"
	"relay/internal/render"
	"relay/internal/store"
	"relay/internal/timeline"
)

// ErrInterrupted marks a clean, resumable stop requested by the interrupt
// hook. The CLI maps it to exit code 75; all frames committed before the
// stop remain durable.
var ErrInterrupted = errors.New("pipeline interrupted at checkpoint boundary")

// FrameInput is one validated source frame handed to the engine.
type FrameInput struct {
	Ref    clock.FrameRef
	PTS    int64
	Rate   clock.Rate
	Digest string
	PNG    []byte
}

// Config configures one run. Interrupt, if non-nil, is evaluated before
// rendering frame idx; returning true stops the run resumably.
type Config struct {
	WorkDir   string
	CanvasW   int
	CanvasH   int
	OutRate   clock.Rate
	Layers    []timeline.LayerSpec
	Total     int64
	Interrupt func(idx int64) bool
	// OnQuarantine, if set, fires each time a cache entry is quarantined
	// during the run, before the frame is recomputed.
	OnQuarantine func(bc clock.BadCase)
}

// Report is the terminal summary emitted as key=value lines.
type Report struct {
	BadCases         int    `json:"bad_cases"`
	FrameLocated    string `json:"frame_loc"`
	TruncOffsetErrs  int    `json:"trunc_offset_error"`
	ResumeFrames     int64  `json:"resume_frames"`
	ResumeMS         int64  `json:"resume_ms"`
	OutputSHA256     string `json:"output_sha256"`
	RerunEqual       bool   `json:"rerun_equal"`
	Duplicates       int    `json:"duplicates"`
	Quarantined      int    `json:"quarantined"`
}

// Engine is a resumable pipeline instance bound to one work directory.
type Engine struct {
	cfg      Config
	cache    *store.Cache
	cp       *store.Checkpoint
	composer *render.Composer
	builder  *timeline.Builder
	raw      map[string][]byte // digest -> validated PNG bytes
	bad      []clock.BadCase
	started  int64 // index of first frame rendered this process
}

// NewEngine opens cache and checkpoint and builds the timeline builder.
func NewEngine(cfg Config) (*Engine, error) {
	cache, err := store.NewCache(cfg.WorkDir + "/cache")
	if err != nil {
		return nil, err
	}
	cp, err := store.OpenCheckpoint(cfg.WorkDir)
	if err != nil {
		return nil, err
	}
	builder, err := timeline.NewBuilder(cfg.CanvasW, cfg.CanvasH, cfg.OutRate, cfg.Layers)
	if err != nil {
		return nil, err
	}
	return &Engine{
		cfg: cfg, cache: cache, cp: cp,
		composer: render.NewComposer(render.DefaultDecoder, nil),
		builder:  builder, raw: map[string][]byte{},
	}, nil
}

// Observe registers a validated frame and makes its bytes available to the
// renderer. It must be called for every good frame before Run, in track
// order per track.
func (e *Engine) Observe(in FrameInput) error {
	e.raw[in.Digest] = in.PNG
	return e.builder.Observe(frameLikeAdapter{in})
}

// RecordBadCase registers an input-layer fault (truncation, CRC, digest) so
// the final report can account for every quarantined frame.
func (e *Engine) RecordBadCase(bc clock.BadCase) { e.bad = append(e.bad, bc) }

// Checkpoint exposes the ledger so the CLI can inspect committed results.
func (e *Engine) Checkpoint() *store.Checkpoint { return e.cp }

// RecordedBadCases returns all bad cases accumulated during this process
// (input-layer faults recorded via RecordBadCase plus cache quarantines).
func (e *Engine) RecordedBadCases() []clock.BadCase {
	return append([]clock.BadCase(nil), e.bad...)
}

// Run renders frames from the last committed index up to cfg.Total. The
// boolean reports whether the run reached the end (false means interrupted).
func (e *Engine) Run() (bool, error) {
	start := e.cp.LastComplete() + 1
	e.started = start
	for idx := start; idx < e.cfg.Total; idx++ {
		if e.cfg.Interrupt != nil && e.cfg.Interrupt(idx) {
			return false, ErrInterrupted
		}
		plan, err := e.builder.BuildPlan(idx)
		if err != nil {
			return false, err
		}
		pr := buildProvenance(plan, e.cfg.Layers, nil)
		key := cacheKeyFor(pr)

		data, cacheFault := e.cache.Get(key)
		if cacheFault != nil {
			// Re-anchor the generic cache fault to this output frame and
			// mark it frame-located, then fall through to recompute.
			frameFault := clock.BadCase{
				Ref: clock.FrameRef{Node: "edge-1", Track: "output", Seq: idx},
				Phase: clock.PhaseCache, Kind: cacheFault.Kind,
				Reason: cacheFault.Reason, Digest: key.String(), FrameLoc: true,
			}
			e.bad = append(e.bad, frameFault)
			if e.cfg.OnQuarantine != nil {
				e.cfg.OnQuarantine(frameFault)
			}
		}
		if data == nil {
			data, err = e.composer.Compose(plan, e.raw)
			if err != nil {
				return false, err
			}
			if err := e.cache.Put(key, data); err != nil {
				return false, err
			}
		}
		sum := sha256.Sum256(data)
		res := store.FrameResult{
			Index: idx, PTSMS: plan.PTSMS,
			OutputSHA: hex.EncodeToString(sum[:]),
			CacheID:   key.String(), Sources: pr.SourceDigests,
		}
		if err := e.cp.Commit(res); err != nil {
			return false, err
		}
	}
	return true, nil
}

// BuildReport computes the terminal summary from committed results and the
// recorded bad cases. baseline, when non-nil, is the full-rerun result list
// compared frame-by-frame for byte-identical output hashes.
func (e *Engine) BuildReport(resumeMS int64, baseline []store.FrameResult) Report {
	results := e.cp.Results()
	located := 0
	truncErr := 0
	for _, bc := range e.bad {
		if bc.FrameLoc {
			located++
		}
		if bc.Kind == clock.KindTruncation && bc.Offset < 0 {
			truncErr++
		}
	}
	rep := Report{
		BadCases:        len(e.bad),
		FrameLocated:    itoa(located) + "/" + itoa(len(e.bad)),
		TruncOffsetErrs: truncErr,
		ResumeFrames:    e.cfg.Total - e.started,
		ResumeMS:        resumeMS,
		OutputSHA256:    manifestHash(results),
		Duplicates:      e.cp.DuplicateCount(),
		Quarantined:     e.cache.QuarantineCount(),
	}
	if baseline != nil {
		rep.RerunEqual = equalHashes(results, baseline)
	}
	return rep
}

func manifestHash(results []store.FrameResult) string {
	h := sha256.New()
	for _, r := range results {
		h.Write([]byte(r.OutputSHA))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func equalHashes(a, b []store.FrameResult) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].OutputSHA != b[i].OutputSHA {
			return false
		}
	}
	return true
}

// ElapsedMS is a small helper so callers time resume runs consistently.
func ElapsedMS(start time.Time) int64 {
	return time.Since(start).Milliseconds()
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// frameLikeAdapter bridges FrameInput to the timeline.FrameLike interface.
type frameLikeAdapter struct{ in FrameInput }

func (a frameLikeAdapter) Ref() clock.FrameRef  { return a.in.Ref }
func (a frameLikeAdapter) PTS() int64           { return a.in.PTS }
func (a frameLikeAdapter) Rate() clock.Rate     { return a.in.Rate }
func (a frameLikeAdapter) Digest() string       { return a.in.Digest }
