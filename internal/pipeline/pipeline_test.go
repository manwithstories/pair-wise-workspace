package pipeline

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"mediad/internal/clock"
)

func baseCfg() Configuration {
	return Configuration{Seed: 71, Duration: 30 * time.Second, Tracks: 4,
		Rate: clock.Rate25, Concurrency: 4, DriftPPM: 600}
}

func withFaults(f ...string) Configuration {
	c := baseCfg()
	c.Faults = f
	return c
}

func TestHealthyRunPassesGates(t *testing.T) {
	m, err := Run(context.Background(), baseCfg())
	if err != nil {
		t.Fatalf("healthy run errored: %v", err)
	}
	if m.ExitCode != ExitOK {
		t.Fatalf("exit code = %d, errors=%v", m.ExitCode, m.Errors)
	}
	if !m.Passed {
		t.Fatalf("gates failed: %+v", m)
	}
	if m.SyncErrorMS > MaxSyncErrorMS {
		t.Fatalf("sync error %.3f ms", m.SyncErrorMS)
	}
	if m.LossRecoveryRate < MinLossRecoveryRate {
		t.Fatalf("recovery %.4f", m.LossRecoveryRate)
	}
	if m.P95LatencyMS > MaxP95LatencyMS {
		t.Fatalf("p95 %.3f ms", m.P95LatencyMS)
	}
	if m.InputSHA256 == "" || m.OutputSHA256 == "" {
		t.Fatal("digests missing")
	}
	if len(m.NodeLatenciesMS) != 7 {
		t.Fatalf("node latencies = %v", m.NodeLatenciesMS)
	}
}

func TestFullFaultDemoGates(t *testing.T) {
	cfg := withFaults("loss-burst", "wrap", "vfr", "drift")
	cfg.Duration = 60 * time.Second
	m, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("demo run errored: %v (errors=%v)", err, m.Errors)
	}
	if m.ExitCode != ExitOK || !m.Passed {
		t.Fatalf("demo gates failed: exit=%d sync=%.3f recovery=%.3f p95=%.3f errors=%v",
			m.ExitCode, m.SyncErrorMS, m.LossRecoveryRate, m.P95LatencyMS, m.Errors)
	}
	if m.WrapCount == 0 {
		t.Fatal("wrap fault did not produce a wrap")
	}
	if m.DriftSegments == 0 {
		t.Fatal("drift fault produced no segments")
	}
	if m.LostBefore == 0 || m.Retransmitted == 0 {
		t.Fatalf("loss burst not exercised: before=%d retransmitted=%d", m.LostBefore, m.Retransmitted)
	}
	if m.RetryCount == 0 {
		t.Fatal("recovery should be driven by an ingest retry")
	}
}

func TestRepeatedRunDigestsIdentical(t *testing.T) {
	var first *Metrics
	for i := 0; i < 3; i++ {
		m, err := Run(context.Background(), withFaults("loss-burst", "wrap", "vfr", "drift"))
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = m
			continue
		}
		if m.InputSHA256 != first.InputSHA256 {
			t.Fatalf("input digest changed on run %d", i)
		}
		if m.OutputSHA256 != first.OutputSHA256 {
			t.Fatalf("output digest changed on run %d: %s vs %s", i, m.OutputSHA256, first.OutputSHA256)
		}
	}
}

func TestDriftCorrectionBounded(t *testing.T) {
	m, err := Run(context.Background(), withFaults("drift"))
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(float64(m.DriftPPM)) < 300 {
		t.Fatalf("drift estimate implausible: %d", m.DriftPPM)
	}
	if m.SyncErrorMS > MaxSyncErrorMS/2 {
		t.Fatalf("post-correction sync error too high: %.3f ms", m.SyncErrorMS)
	}
}

func TestBadVTTBlocksDownstream(t *testing.T) {
	m, err := Run(context.Background(), withFaults("bad-vtt"))
	if err == nil {
		t.Fatal("expected failure")
	}
	if m.ExitCode != ExitInput {
		t.Fatalf("exit code = %d, want %d", m.ExitCode, ExitInput)
	}
	if m.BlockedDependency != "subtitle" {
		t.Fatalf("blocked dependency = %q", m.BlockedDependency)
	}
	if len(m.BlockedDownstream) == 0 {
		t.Fatal("no blocked downstream nodes")
	}
	var found bool
	for _, e := range m.Errors {
		if contains(e, "captions.vtt:6") {
			found = true
		}
	}
	if !found {
		t.Fatalf("error location missing: %v", m.Errors)
	}
}

func TestTruncatedDeliveredWithGap(t *testing.T) {
	m, err := Run(context.Background(), withFaults("truncated-ts"))
	if err != nil {
		t.Fatalf("truncated capture should deliver with gap, got %v", err)
	}
	if m.ExitCode != ExitInput {
		t.Fatalf("exit code = %d, want %d", m.ExitCode, ExitInput)
	}
	if m.GapCount == 0 || m.TruncatedBytes == 0 {
		t.Fatalf("gap/truncation not reported: gaps=%d truncated=%d", m.GapCount, m.TruncatedBytes)
	}
	if m.OutputSHA256 == "" {
		t.Fatal("prefix delivery lost the output digest")
	}
	if m.GapCount == 0 {
		t.Fatal("gap count missing")
	}
}

func TestMissingRetransmitReportsFirstGap(t *testing.T) {
	m, err := Run(context.Background(), withFaults("missing-retransmit"))
	if err != nil {
		t.Fatalf("gap delivery should complete, got %v", err)
	}
	if m.ExitCode != ExitInput {
		t.Fatalf("exit = %d, want %d (damaged input)", m.ExitCode, ExitInput)
	}
	if m.LostAfter == 0 {
		t.Fatal("no unresolved gaps reported")
	}
	if m.FirstGapSeq < 0 {
		t.Fatalf("first gap seq = %d", m.FirstGapSeq)
	}
	if m.LossRecoveryRate >= MinLossRecoveryRate {
		t.Fatalf("recovery rate should miss the 99%% gate: %f", m.LossRecoveryRate)
	}
}

func TestRateVariants(t *testing.T) {
	for _, r := range []clock.Rate{clock.Rate24, clock.Rate25, clock.Rate30, clock.Rate2997} {
		cfg := baseCfg()
		cfg.Rate = r
		m, err := Run(context.Background(), cfg)
		if err != nil {
			t.Fatalf("rate %v: %v", r, err)
		}
		if m.ExitCode != ExitOK {
			t.Fatalf("rate %v exit=%d errors=%v", r, m.ExitCode, m.Errors)
		}
		if m.SyncErrorMS > MaxSyncErrorMS {
			t.Fatalf("rate %v sync error %.3f", r, m.SyncErrorMS)
		}
	}
}

func TestManifestWrittenToDisk(t *testing.T) {
	cfg := baseCfg()
	cfg.OutDir = t.TempDir()
	m, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if m.ManifestPath == "" {
		t.Fatal("manifest not written")
	}
	if m.OutputSHA256 == "" {
		t.Fatal("output digest empty")
	}
}

func TestInvalidConfigMapsToInput(t *testing.T) {
	cfg := baseCfg()
	cfg.Tracks = 0
	m, err := Run(context.Background(), cfg)
	if err == nil || !IsInputError(err) {
		t.Fatalf("want input error, got %v", err)
	}
	if m.ExitCode != ExitInput {
		t.Fatalf("exit = %d", m.ExitCode)
	}
	if !errors.Is(err, context.Canceled) && m.InputSHA256 != "" && len(m.Errors) == 0 {
		t.Fatal("error text missing")
	}
}

func TestPercentileAndRound(t *testing.T) {
	vals := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if got := percentile(vals, 0.95); got != 10 {
		t.Fatalf("p95 = %v", got)
	}
	if got := percentile(vals, 0.5); got != 5 {
		t.Fatalf("p50 = %v", got)
	}
	if percentile(nil, 0.95) != 0 {
		t.Fatal("empty percentile")
	}
	if round(1.23456, 3) != 1.235 {
		t.Fatalf("round = %v", round(1.23456, 3))
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestAllFaultCombinationsDeterministic(t *testing.T) {
	combos := [][]string{
		{"loss-burst"}, {"wrap"}, {"vfr"}, {"drift"}, {"out-of-order"},
		{"loss-burst", "wrap"}, {"vfr", "drift"}, {"wrap", "drift"},
		{"loss-burst", "wrap", "vfr", "drift"}, {"out-of-order", "loss-burst"},
	}
	for _, faults := range combos {
		cfg := baseCfg()
		cfg.Faults = faults
		first, err := Run(context.Background(), cfg)
		if err != nil {
			t.Fatalf("%v: %v", faults, err)
		}
		for i := 0; i < 2; i++ {
			again, err := Run(context.Background(), cfg)
			if err != nil {
				t.Fatalf("%v run %d: %v", faults, i, err)
			}
			if again.InputSHA256 != first.InputSHA256 || again.OutputSHA256 != first.OutputSHA256 {
				t.Fatalf("%v: digests changed across runs", faults)
			}
		}
	}
}
