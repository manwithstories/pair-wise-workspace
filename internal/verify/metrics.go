// Package verify turns pipeline outputs into the acceptance evidence metrics:
// recovery rate, A/V sync, latency percentiles, deterministic digests and the
// master payload match flag.
package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"time"

	"archivist/internal/demux"
	"archivist/internal/fanin"
	"archivist/internal/remux"
	"archivist/internal/repair"
)

// Metrics is the complete evidence set rendered by the demo CLI.
type Metrics struct {
	AVSyncMaxMs         float64
	LossRecoveryRate    float64
	UnrecoverableGroups int
	BoundaryMismatch    int
	MasterPayloadMatch  bool
	P95Ms               float64
	RepeatDigestEqual   bool
	Digest              string
}

// StageTime records one named stage's elapsed wall time.
type StageTime struct {
	Stage string
	Took  time.Duration
}

// Input is everything needed to derive the evidence metrics.
type Input struct {
	Bundle         *demux.Bundle
	Report         *repair.Report
	Boundary       *fanin.Report
	Output         *remux.Output
	StageTimes     []StageTime
	Originals      map[string][]byte // path -> original master payload, pre-pipeline
	ClockFaults    int
	BoundaryFaults int
}

// Compute derives all metrics. The digest covers only deterministic inputs
// (record paths, sizes, hashes, payloads) so identical inputs hash identically
// regardless of wall-clock timing.
func Compute(in Input) Metrics {
	m := Metrics{
		AVSyncMaxMs:         in.Boundary.AVSyncMaxMs,
		UnrecoverableGroups: in.Report.UnrecoverableGroups,
		BoundaryMismatch:    in.BoundaryFaults + in.ClockFaults,
		MasterPayloadMatch:  masterMatch(in.Bundle, in.Originals),
		P95Ms:               percentile95(in.StageTimes),
	}
	if in.Report.RecoverableMissing > 0 {
		m.LossRecoveryRate = float64(in.Report.RecoveredMissing) / float64(in.Report.RecoverableMissing)
	} else {
		m.LossRecoveryRate = 1.0
	}
	m.Digest = DigestBundle(in.Bundle)
	return m
}

// masterMatch checks that every master rendition payload still equals the
// original bytes the generator produced (no re-encode, no corruption).
func masterMatch(b *demux.Bundle, originals map[string][]byte) bool {
	for _, r := range b.Records {
		if r.Kind != demux.KindFrame || r.Rendition != "master" {
			continue
		}
		want, ok := originals[r.Path]
		if !ok {
			return false
		}
		if !equalBytes(r.Payload, want) {
			return false
		}
	}
	return len(originals) > 0
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// percentile95 returns the nearest-rank P95 of stage durations in milliseconds.
func percentile95(times []StageTime) float64 {
	if len(times) == 0 {
		return 0
	}
	values := make([]float64, 0, len(times))
	for _, t := range times {
		values = append(values, float64(t.Took.Microseconds())/1000.0)
	}
	sort.Float64s(values)
	rank := ceilDiv(95*len(values), 100)
	if rank < 1 {
		rank = 1
	}
	return values[rank-1]
}

func ceilDiv(a, b int) int { return (a + b - 1) / b }

// DigestBundle hashes all records in a canonical order so repeated runs over
// the same logical input produce the same digest.
func DigestBundle(b *demux.Bundle) string {
	keys := make([]string, 0, len(b.Records))
	byKey := make(map[string]*demux.Record, len(b.Records))
	for _, r := range b.Records {
		key := r.Path + "|" + strconv.FormatInt(r.Seq, 10) + "|" + strconv.FormatInt(r.Window, 10)
		keys = append(keys, key)
		byKey[key] = r
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		r := byKey[k]
		s := sha256.Sum256(r.Payload)
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write(s[:])
		h.Write([]byte{0})
		h.Write([]byte(r.PTS.String()))
		h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}
