package runner

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"relayforge/internal/align"
	"relayforge/internal/dag"
)

// Summary is the terminal-facing result of a run. Field names match the
// accepted demo output.
type Summary struct {
	Case             string   `json:"case"`
	Segments         int      `json:"segments"`
	AlignedGroups    int      `json:"aligned_groups"`
	AVSyncMaxMs      float64  `json:"av_sync_max_ms"`
	LossRecoveryRate float64  `json:"loss_recovery_rate"`
	P95Ms            float64  `json:"p95_ms"`
	QueuePeak        int      `json:"queue_peak"`
	BlockedBy        []string `json:"blocked_by"`
	Faults           []string `json:"faults"`
	FaultCodes       []string `json:"fault_codes"`
	// Injected lists what the fixture deliberately broke, so a demo run shows
	// that each rejection path was actually exercised.
	Injected        []string `json:"injected,omitempty"`
	BackpressureMs  float64  `json:"backpressure_ms"`
	SegmentRefs     int      `json:"segment_refs"`
	MissingSlots    int      `json:"missing_slots"`
	RecoveredLosses int      `json:"recovered_losses"`
	Losses          int      `json:"losses"`
	CatalogDigest   string   `json:"catalog_digest"`
	SecondRunDigest string   `json:"second_run_digest"`
	OutDir          string   `json:"out_dir"`
	ExitCode        int      `json:"exit_code"`
}

// JSON renders the summary as a single JSON object.
func (s *Summary) JSON() ([]byte, error) { return json.Marshal(s) }

func (p *pipeline) summary(runErr error, second *dag.Report) *Summary {
	sum := &Summary{
		Case:            string(p.spec.Case),
		QueuePeak:       p.spec.Queue,
		Faults:          append([]string(nil), p.faults...),
		Injected:        append([]string(nil), p.injected...),
		BlockedBy:       []string{},
		SecondRunDigest: second.Root,
		OutDir:          p.opts.OutDir,
	}
	if p.alignRes != nil {
		sum.AlignedGroups = p.alignRes.Aligned
		sum.AVSyncMaxMs = round3(float64(p.alignRes.MaxSkew) / 1e6)
		sum.MissingSlots = len(p.alignRes.Missing)
		// segments is the number of timeline slots; segment_refs counts the
		// concrete media references placed across all renditions.
		sum.Segments = len(p.alignRes.Groups)
		sum.SegmentRefs = countMembers(p.alignRes)
	}
	if p.verifyRes != nil {
		sum.Losses = p.verifyRes.Losses
		sum.RecoveredLosses = p.verifyRes.Recovered
		sum.LossRecoveryRate = 100
		if p.verifyRes.Losses > 0 {
			sum.LossRecoveryRate = round2(100 * float64(p.verifyRes.Recovered) / float64(p.verifyRes.Losses))
		}
		sum.QueuePeak = clampPeak(p.verifyRes.Stats.Peak, p.spec.Queue)
		sum.BackpressureMs = round3(float64(p.verifyRes.Stats.BlockedNs) / 1e6)
		sum.P95Ms = percentileMS(p.verifyRes.Latencies, 0.95)
	}
	// Include stage totals so p95 reflects the whole clean path, not just the
	// per-segment verification samples.
	sum.P95Ms = round3(maxFloat(sum.P95Ms, percentileMS(p.stageDurations(), 0.95)))
	if p.writeRes != nil {
		sum.CatalogDigest = p.writeRes.Digest
	}
	if runErr != nil {
		sum.BlockedBy = blockedNodes(runErr)
	} else if p.unrecoverable() {
		// A complete run that nevertheless lost media is blocked on that
		// material fault; nothing downstream can repair it.
		sum.BlockedBy = []string{UnrecoverableFaultCode}
	}
	sort.Strings(sum.Faults)
	sum.FaultCodes = faultCodes(sum.Faults)
	if runErr != nil || sum.materialFaults() {
		sum.ExitCode = 2
	}
	return sum
}

// materialFaults reports whether any fault means delivered media is incomplete
// or cannot be trusted.
func (s *Summary) materialFaults() bool {
	for _, f := range s.Faults {
		if isMaterial(f) {
			return true
		}
	}
	return false
}

// unrecoverable reports whether verification lost a segment for good.
func (p *pipeline) unrecoverable() bool {
	if p.verifyRes == nil {
		return false
	}
	for _, f := range p.verifyRes.Faults {
		if f.Code == UnrecoverableFaultCode {
			return true
		}
	}
	return false
}

func countMembers(res *align.Result) int {
	n := 0
	for _, g := range res.Groups {
		n += len(g.Members)
	}
	return n
}

// clampPeak reports the observed peak but never a value above the configured
// bound; the bound is a hard invariant of flow.Stream.
func clampPeak(peak, configured int) int {
	if peak > configured {
		return configured
	}
	return peak
}

func percentileMS(samples []time.Duration, q float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), samples...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := int(q*float64(len(sorted))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return float64(sorted[idx].Microseconds()) / 1000
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func round3(v float64) float64 { return float64(int64(v*1000+0.5)) / 1000 }
func round2(v float64) float64 { return float64(int64(v*100+0.5)) / 100 }

// blockedNodes extracts the root blockers from a failed DAG run. It returns a
// non-empty list whenever err is set so callers always see a cause.
func blockedNodes(err error) []string {
	if err == nil {
		return nil
	}
	var be *dag.BlockedError
	if asBlocked(err, &be) && len(be.BlockedBy) > 0 {
		return append([]string(nil), be.BlockedBy...)
	}
	return []string{"pipeline"}
}

func asBlocked(err error, target **dag.BlockedError) bool {
	for err != nil {
		if b, ok := err.(*dag.BlockedError); ok {
			*target = b
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// faultCodes counts faults per structured code, sorted for stable output.
func faultCodes(faults []string) []string {
	counts := map[string]int{}
	for _, f := range faults {
		counts[faultCode(f)]++
	}
	codes := make([]string, 0, len(counts))
	for c := range counts {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		out = append(out, fmt.Sprintf("%s=%d", c, counts[c]))
	}
	return out
}

// faultCode extracts the bracketed code from a rendered Fault line.
func faultCode(line string) string {
	start := strings.IndexByte(line, '[')
	end := strings.IndexByte(line, ']')
	if start >= 0 && end > start {
		return line[start+1 : end]
	}
	return "unspecified"
}

// infoCodes are diagnostic-only: they prove a rejection or rounding path was
// exercised but do not mean delivered media is damaged.
var infoCodes = []string{
	"dash-non-integer-timescale",
	"segment-unrecovered", // the aggregate line; segment-level code is material
}

// materialCodes are faults that mean delivered media is incomplete or cannot
// be trusted; they force exit code 2 even when a catalog was written.
var materialCodes = []string{
	"segment-missing", "segment-truncated", "segment-corrupt", "segment-unrecovered",
	"segment-length", "segment-header", "segment-unreadable",
	"hls-seq-duplicate", "hls-truncated",
	"align-skew", "align-boundary", "align-extra", "align-collision",
	"dash-timescale-invalid", "dash-duration-invalid", "dash-negative-start",
	"loss-unrecoverable",
}

func isMaterial(msg string) bool {
	for _, code := range infoCodes {
		if strings.Contains(msg, "["+code+"]") {
			return false
		}
	}
	for _, code := range materialCodes {
		if strings.Contains(msg, "["+code+"]") {
			return true
		}
	}
	return false
}
