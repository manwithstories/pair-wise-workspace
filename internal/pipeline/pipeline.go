// Package pipeline wires the subsystems into the acceptance demo: it
// generates a seeded fixture, walks the dependency DAG, and reports the
// metrics required by the acceptance criteria as JSON.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"mediad/internal/clock"
)

// Configuration is the resolved demo request.
type Configuration struct {
	Seed     int64
	Duration time.Duration
	Tracks   int
	Faults   []string
	Rate     clock.Rate
	// OutDir receives the manifest and the remuxed transport stream when set.
	OutDir string
	// Concurrency bounds DAG parallelism.
	Concurrency int
	// DriftPPM controls the synthetic device drift for the drift fault.
	DriftPPM int64
}

// Exit codes required by the acceptance contract.
const (
	ExitOK      = 0
	ExitMetrics = 1
	ExitInput   = 2
)

// Metrics are the JSON fields printed by the demo command.
type Metrics struct {
	SyncErrorMS       float64 `json:"sync_error_ms"`
	LossRecoveryRate  float64 `json:"loss_recovery_rate"`
	P95LatencyMS      float64 `json:"p95_latency_ms"`
	RetryCount        int     `json:"retry_count"`
	BlockedDependency string  `json:"blocked_dependency,omitempty"`
	InputSHA256       string  `json:"input_sha256"`
	OutputSHA256      string  `json:"output_sha256"`

	// Supplementary diagnostics (not part of the metric gate).
	Faults            []string           `json:"faults"`
	Seed              int64              `json:"seed"`
	Tracks            int                `json:"tracks"`
	Rate              string             `json:"rate"`
	DurationMS        int64              `json:"duration_ms"`
	PacketCount       int                `json:"packet_count"`
	SampleCount       int                `json:"sample_count"`
	SubtitleCues      int                `json:"subtitle_cues"`
	DriftSegments     int                `json:"drift_segments"`
	DriftPPM          int64              `json:"drift_ppm"`
	WrapCount         int64              `json:"wrap_count"`
	LostBefore        int                `json:"lost_before"`
	LostAfter         int                `json:"lost_after"`
	Retransmitted     int                `json:"retransmitted"`
	GapCount          int                `json:"gap_count"`
	FirstGapSeq       int64              `json:"first_gap_seq"`
	TruncatedBytes    int                `json:"truncated_bytes"`
	UnknownPIDs       []string           `json:"unknown_pids,omitempty"`
	ContinuityGaps    int                `json:"continuity_gaps"`
	NodeCount         int                `json:"node_count"`
	NodeLatenciesMS   map[string]float64 `json:"node_latencies_ms,omitempty"`
	BlockedDownstream []string           `json:"blocked_downstream,omitempty"`
	Errors            []string           `json:"errors,omitempty"`
	Notes             []string           `json:"notes,omitempty"`
	ManifestPath      string             `json:"manifest_path,omitempty"`
	OutputPath        string             `json:"output_path,omitempty"`
	RemuxSamples      int                `json:"remux_samples"`
	// ExitCode is computed from the metric gates and input validity.
	ExitCode int `json:"exit_code"`
	// Passed is true only when every metric gate holds.
	Passed bool `json:"passed"`
}

// Gate thresholds from the acceptance criteria.
const (
	MaxSyncErrorMS      = 20.0
	MinLossRecoveryRate = 0.99
	MaxP95LatencyMS     = 350.0
)

// gate evaluates the pass/fail rules.
func (m *Metrics) gate() {
	m.Passed = m.ExitCode == ExitOK &&
		m.SyncErrorMS <= MaxSyncErrorMS &&
		m.LossRecoveryRate >= MinLossRecoveryRate &&
		m.P95LatencyMS <= MaxP95LatencyMS
	if m.ExitCode == ExitOK && !m.Passed {
		m.ExitCode = ExitMetrics
	}
}

// DurationString renders a duration for JSON.
func DurationString(d time.Duration) string { return d.String() }

// sortedCopy returns a sorted copy of s.
func sortedCopy(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// errInput marks an invalid-input failure (exit code 2).
var errInput = errors.New("invalid input")

// IsInputError reports whether err should map to exit code 2.
func IsInputError(err error) bool {
	var ie *InputError
	return errors.As(err, &ie)
}

// InputError describes rejected input with its location.
type InputError struct {
	Err error
}

// Error implements error.
func (e *InputError) Error() string { return e.Err.Error() }

// Unwrap allows errors.Is/As through.
func (e *InputError) Unwrap() error { return e.Err }

func inputf(format string, args ...any) error {
	return &InputError{Err: fmt.Errorf(format, args...)}
}

// Run executes the demo with the given configuration. The returned metrics
// are always populated, even on failure, so the caller can print them.
func Run(ctx context.Context, cfg Configuration) (*Metrics, error) {
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 4
	}
	return runPipeline(ctx, cfg)
}
