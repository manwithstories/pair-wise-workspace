package selftest

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/clearliu/archivectl/clock"
	"github.com/clearliu/archivectl/pipeline"
	"github.com/clearliu/archivectl/transport"
)

// Metrics is the acceptance metric block printed at the end of a run.
type Metrics struct {
	RoundtripRate       float64 `json:"roundtrip_rate"`
	KeyframeHitRate     float64 `json:"keyframe_hit_rate"`
	SegmentHashOK       bool    `json:"segment_hash_ok"`
	SegmentCount        int     `json:"segment_count"`
	MaxBoundaryDriftMs  float64 `json:"max_boundary_drift_ms"`
	RecoveredPackets    int     `json:"recovered_packets"`
	ManifestSHA256      string  `json:"manifest_sha256"`
}

// RunResult aggregates the three link paths and the final metrics.
type RunResult struct {
	Seed      int64
	Success   *PathResult
	Damaged   *PathResult
	Recovered *PathResult
	Metrics   Metrics
}

// pathState is the persisted outcome of one committed link path. It lets a
// resumed run reproduce metrics without re-injecting damage, which would
// otherwise double-count recovered packets.
type pathState struct {
	RoundtripOK    int             `json:"roundtrip_ok"`
	RoundtripTotal int             `json:"roundtrip_total"`
	Recovered      int             `json:"recovered"`
	FirstFail      int64           `json:"first_fail"`
	Failed         bool            `json:"failed"`
	ManifestHash   string          `json:"manifest_hash"`
	SegmentCount   int             `json:"segment_count"`
	KeyframeHits   int             `json:"keyframe_hits"`
	KeyframeTotal  int             `json:"keyframe_total"`
	MaxDriftMs     float64         `json:"max_drift_ms"`
	HashOK         bool            `json:"hash_ok"`
	Hashes         []string        `json:"hashes"`
}

// stateFile is the resume bookkeeping written after each committed path.
type stateFile struct {
	Seed      int64                 `json:"seed"`
	Paths     map[string]*pathState `json:"paths"`
	MasterSHA string                `json:"master_sha256"`
}

func newStateFile() *stateFile {
	return &stateFile{Paths: map[string]*pathState{}}
}

// Run executes the full self-test under root and returns the result. On a
// second invocation it reads the resume state and skips paths already
// committed, never re-counting their recovered packets or overwriting
// complete segments.
func Run(ctx context.Context, seed int64, root string) (*RunResult, error) {
	p := Layout(root)
	if err := mkdir(p); err != nil {
		return nil, err
	}
	state, statePath, err := loadState(p)
	if err != nil {
		return nil, err
	}
	state.Seed = seed

	tc, err := pipeline.NewTranscoder()
	if err != nil {
		return nil, err
	}

	// 8-second master guarantees at least six 1-second segments per layer.
	const durationSec = 8
	if !exists(p.Master) {
		if err := GenerateMaster(ctx, tc, pipeline.DefaultSegmentConfig(), p.Master, durationSec); err != nil {
			return nil, err
		}
	}

	eng := newEngine(seed)
	res := &RunResult{Seed: seed}

	// runOne executes a path unless it is already committed, persisting
	// the outcome so an interrupted run resumes without re-counting.
	runOne := func(name, dir string, plan transport.DamagePlan) *PathResult {
		if state.done(name) {
			return state.restore(name)
		}
		pr, perr := eng.runPath(ctx, tc, p.Master, dir, name, plan)
		if perr != nil {
			return &PathResult{Name: name, Failed: perr, FirstFail: -1}
		}
		state.snapshot(name, pr)
		if werr := state.write(statePath); werr != nil {
			return &PathResult{Name: name, Failed: werr}
		}
		return pr
	}

	res.Success = runOne("success", filepath.Join(p.Success, "clean"), transport.DamagePlan{})
	res.Damaged = runOne("damaged", filepath.Join(p.Damaged, "overlimit"), transport.OverLimitPlan())
	res.Recovered = runOne("recovered", filepath.Join(p.Recovered, "healed"), transport.DefaultRecoverablePlan())

	// A hard I/O/setup failure surfaces as a process fault; the damaged
	// path's expected unrecoverable fault is a demonstration outcome.
	for _, pr := range []*PathResult{res.Success, res.Recovered} {
		if f := clock.AsFault(pr.Failed); f != nil && f.Class != clock.FaultUnrecoverable {
			return nil, pr.Failed
		}
	}

	res.Metrics = computeMetrics(res)
	return res, nil
}

func computeMetrics(res *RunResult) Metrics {
	m := Metrics{}
	// Recovered path is the acceptance surface: it must fully round-trip.
	rec := res.Recovered
	if rec != nil && rec.Report != nil {
		m.SegmentCount = rec.Report.SegmentCount
		m.KeyframeHitRate = rec.Report.KeyframeHitRate()
		m.MaxBoundaryDriftMs = float64(rec.Report.MaxBoundaryDrift) /
			float64(clock.NanosecondsPerMillisecond)
		m.RecoveredPackets = rec.Recovered
		m.ManifestSHA256 = hexSum(rec.ManifestID)
		m.SegmentHashOK = rec.Report.OK
		// Round-trip rate is the fraction of segments whose recovered
		// bytes exactly matched their source across every rendition.
		if rec.RoundtripTotal > 0 {
			m.RoundtripRate = float64(rec.RoundtripOK) / float64(rec.RoundtripTotal)
		}
	}
	return m
}

func hexSum(b [32]byte) string {
	const hexd = "0123456789abcdef"
	out := make([]byte, 64)
	for i, v := range b {
		out[i*2] = hexd[v>>4]
		out[i*2+1] = hexd[v&0x0f]
	}
	return string(out)
}

// ---- resume state ----

func statePathFor(p Paths) string { return filepath.Join(p.Root, "resume-state.json") }

func loadState(p Paths) (*stateFile, string, error) {
	path := statePathFor(p)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return newStateFile(), path, nil
	}
	if err != nil {
		return nil, path, clock.NewFault(clock.FaultIO, -1, "selftest", "read state: %v", err)
	}
	s := newStateFile()
	if err := json.Unmarshal(raw, s); err != nil {
		return nil, path, clock.NewFault(clock.FaultInvalidInput, -1, "selftest", "state parse: %v", err)
	}
	if s.Paths == nil {
		s.Paths = map[string]*pathState{}
	}
	return s, path, nil
}

func (s *stateFile) done(name string) bool {
	_, ok := s.Paths[name]
	return ok
}

// snapshot persists one path's metrics so a resume never re-runs damage.
func (s *stateFile) snapshot(path string, pr *PathResult) {
	ps := &pathState{
		RoundtripOK:    pr.RoundtripOK,
		RoundtripTotal: pr.RoundtripTotal,
		Recovered:      pr.Recovered,
		FirstFail:      pr.FirstFail,
		Failed:         pr.Failed != nil,
		ManifestHash:   hexSum(pr.ManifestID),
		HashOK:         pr.Report != nil && pr.Report.OK,
	}
	if pr.Report != nil {
		ps.SegmentCount = pr.Report.SegmentCount
		ps.KeyframeHits = pr.Report.KeyframeHits
		ps.KeyframeTotal = pr.Report.KeyframeTotal
		ps.MaxDriftMs = float64(pr.Report.MaxBoundaryDrift) /
			float64(clock.NanosecondsPerMillisecond)
	}
	ps.Hashes = append([]string(nil), pr.SegmentHashes...)
	s.Paths[path] = ps
}

func (s *stateFile) write(path string) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return clock.NewFault(clock.FaultIO, -1, "selftest", "state marshal: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return clock.NewFault(clock.FaultIO, -1, "selftest", "state write: %v", err)
	}
	return nil
}

// restore rebuilds a PathResult from persisted state for a resumed path.
func (s *stateFile) restore(name string) *PathResult {
	ps := s.Paths[name]
	if ps == nil {
		return nil
	}
	pr := &PathResult{
		Name:           name,
		Recovered:      ps.Recovered,
		FirstFail:      ps.FirstFail,
		RoundtripOK:    ps.RoundtripOK,
		RoundtripTotal: ps.RoundtripTotal,
		SegmentHashes:  append([]string(nil), ps.Hashes...),
	}
	if ps.Failed {
		pr.Failed = clock.NewFault(clock.FaultUnrecoverable, ps.FirstFail, "selftest",
			"%s exceeded recovery budget (restored from resume state)", name)
	}
	pr.Report = &pipeline.AlignmentReport{
		SegmentCount:  ps.SegmentCount,
		KeyframeHits:  ps.KeyframeHits,
		KeyframeTotal: ps.KeyframeTotal,
		OK:            ps.HashOK,
	}
	// Re-decode the persisted manifest hash into the 32-byte identifier.
	if decoded, err := hex.DecodeString(ps.ManifestHash); err == nil && len(decoded) == 32 {
		copy(pr.ManifestID[:], decoded)
	}
	return pr
}
