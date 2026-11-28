// Package fanout runs one independent processing task per variant.
//
// Each variant owns its decoder (and therefore its own timestamp-unwrap
// state), so a corrupted segment or PTS reset in one rendition never
// contaminates another. Workers run concurrently and report into the shared
// fault model; per-variant recovery means a quarantined segment does not stop
// later segments of the same variant from being processed.
package fanout

import (
	"context"
	"sync"

	"metaaudit/internal/fault"
	"metaaudit/internal/metadata"
	"metaaudit/internal/source"
)

// VariantRun is one variant's ordered decode outcome.
type VariantRun struct {
	VariantID string
	Name      string
	Bandwidth uint32
	Results   []metadata.SegmentResult
}

// Options controls a fan-out run.
type Options struct {
	// ClockRate is the source timestamp rate (90000 for MPEG PTS/PCR).
	ClockRate int64
	// InterruptAfter stops scheduling new segments once this many segments
	// have been processed across all variants. Zero means no interruption.
	InterruptAfter int
	// Skip, when non-nil, reports variant/seq pairs already committed in a
	// previous run; they are not decoded again (idempotent resume).
	Skip func(variant string, seq int64) bool
}

// Run decodes every variant concurrently. The returned runs are ordered by
// variant ID regardless of goroutine completion order. Context cancellation
// (e.g. the demo interrupt) makes workers stop at the next segment
// boundary; partial results are returned together with ctx.Err().
func Run(ctx context.Context, idx *source.Index, fl *fault.Log, opts Options) ([]VariantRun, error) {
	if opts.ClockRate == 0 {
		opts.ClockRate = 90000
	}
	runs := make([]VariantRun, len(idx.Variants))
	var (
		wg      sync.WaitGroup
		counter int
		mu      sync.Mutex
	)
	for vi, v := range idx.Variants {
		wg.Add(1)
		go func(vi int, v source.Variant) {
			defer wg.Done()
			dec, err := metadata.NewDecoder(opts.ClockRate, fl)
			if err != nil {
				fl.Add(fault.New(fault.CodeIndexGap, fault.SeverityBlocking,
					"fanout", "decoder init failed: "+err.Error()))
				return
			}
			run := VariantRun{VariantID: v.ID, Name: v.Name, Bandwidth: v.Bandwidth}
			// Publish even partial runs: an interrupt must not lose results
			// already decoded before the stop point.
			defer func() {
				mu.Lock()
				runs[vi] = run
				mu.Unlock()
			}()
			for _, seg := range v.Segments {
				if ctx.Err() != nil {
					return
				}
				if opts.Skip != nil && opts.Skip(v.ID, seg.Seq) {
					run.Results = append(run.Results, metadata.SegmentResult{
						Variant:       v.ID,
						Seq:           seg.Seq,
						Path:          seg.Path,
						Status:        "resumed",
						Reason:        "segment already committed in checkpoint",
						DurationTicks: durationToTicks(seg.Duration),
					})
					continue
				}
				if !claim(&mu, &counter, opts.InterruptAfter) {
					return
				}
				if seg.Discontinuity {
					fl.Add(fault.Record{
						Code: fault.CodeDiscontinuity, Severity: fault.SeverityRecovered,
						Variant: v.ID, Seq: seg.Seq, ByteOffset: -1, Ticks: -1,
						Stage: "fanout",
						Msg:   "explicit EXT-X-DISCONTINUITY in source index",
					})
				}
				res := dec.DecodeSegment(v.ID, seg.Seq, seg.Path, seg.Missing)
				// Index durations are authoritative for the timeline, so even
				// skipped gap pages keep their nominal length.
				res.DurationTicks = durationToTicks(seg.Duration)
				run.Results = append(run.Results, res)
			}
		}(vi, v)
	}
	wg.Wait()
	return runs, ctx.Err()
}

// claim atomically reserves one processing slot. A non-positive limit means
// unlimited; otherwise exactly limit claims succeed across all workers.
func claim(mu *sync.Mutex, counter *int, limit int) bool {
	if limit <= 0 {
		return true
	}
	mu.Lock()
	defer mu.Unlock()
	if *counter >= limit {
		return false
	}
	*counter = *counter + 1
	return true
}

// durationToTicks converts an EXTINF duration (seconds) to whole shared
// ticks, rounding to the nearest tick. Fixture durations are tick-exact.
func durationToTicks(seconds float64) int64 {
	return int64(seconds*float64(90000) + 0.5)
}
