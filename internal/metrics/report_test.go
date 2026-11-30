package metrics

import (
	"strings"
	"testing"
)

func TestPercentile(t *testing.T) {
	s := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if got := Percentile(s, 50); got != 5.5 {
		t.Fatalf("p50=%v", got)
	}
	if got := Percentile(s, 95); got < 9.4 || got > 9.6 {
		t.Fatalf("p95=%v", got)
	}
	if got := Percentile(nil, 95); got != 0 {
		t.Fatalf("empty=%v", got)
	}
	if got := Percentile([]float64{7}, 95); got != 7 {
		t.Fatalf("single=%v", got)
	}
}

func TestMaxAbs(t *testing.T) {
	if got := MaxAbs([]float64{-3, 1.5, 2}); got != 3 {
		t.Fatalf("maxabs=%v", got)
	}
	if got := MaxAbs(nil); got != 0 {
		t.Fatalf("empty=%v", got)
	}
}

func TestReportLines(t *testing.T) {
	r := Report{
		Frames: 1200, SyncErrorMs: 0.5, PacketRecoveryRate: 1,
		P95LatencyMs: 2.5, CorruptionsTotal: 10, CorruptionsRecovered: 10,
		IndexRebuilt: true, ResumeHashEqual: true,
	}
	out := r.String()
	for _, want := range []string{
		"frames=1200", "sync_error_ms=0.500", "packet_recovery_rate=1.0000",
		"p95_latency_ms=2.500", "corruptions_recovered=10",
		"index_rebuilt=true", "resume_hash_equal=true",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺少 %s in:\n%s", want, out)
		}
	}
}
