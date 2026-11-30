// Package runner separates index building (scan) from streaming execution
// (run). Execution is bounded by a fixed worker pool, resumable through the
// persisted index, cancellation-safe and always merged back in manifest order.
package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"sync"

	"pairflow/internal/clock"
	"pairflow/internal/index"
	"pairflow/internal/manifest"
	"pairflow/internal/model"
	"pairflow/internal/probe"
)

// MaxWorkers caps concurrency so memory stays bounded regardless of segment
// count. Each in-flight segment holds at most one 188-byte packet buffer.
const MaxWorkers = 4

// DurationTolerance is the acceptable relative drift between declared and
// measured segment duration before an issue is raised.
const DurationTolerance = 0.15

// ScanResult summarizes one full scan for the CLI layer.
type ScanResult struct {
	Index          *index.Index
	Issues         []model.Issue
	DriftPPM       int64
	FirstBad       *model.FirstBadPacket
	KeyframeP95Ms  int64
}

// Scan parses the manifest, probes every available segment and writes a fresh
// index. Missing or unreadable segments are recorded as issues and skipped so
// one bad reference never aborts the whole scan.
func Scan(ctx context.Context, m *manifest.Manifest, indexPath string) (*ScanResult, error) {
	idx, err := index.FromManifest(m)
	if err != nil {
		return nil, err
	}
	out := &ScanResult{Index: idx}

	unwapper := clock.NewUnwapper()      // cross-segment PTS axis
	var timelineCursor int64
	var allGaps []int64
	var badOnce sync.Once

	for i := range idx.Segments {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		rec := &idx.Segments[i]
		rec.TimelineStartMs = clock.TicksToMillis(timelineCursor)
		seg := m.Segments[i]

		if !seg.Exists || seg.AbsPath == "" {
			rec.State = model.StateMissing
			rec.Issues = append(rec.Issues, model.Issue{
				Class:        model.IssueMissingSegment,
				Confidence:   model.ConfidenceDirect,
				SegmentURI:   seg.URI,
				SegmentIndex: i,
				PacketOffset: -1,
				PacketIndex:  -1,
				Source:       "runner.scan",
			})
			continue
		}

		res, err := probe.ScanFile(seg.AbsPath, i, seg.URI)
		if err != nil {
			rec.State = model.StateFailed
			rec.Issues = append(rec.Issues, model.Issue{
				Class:        model.IssueManifestUnreadable,
				Confidence:   model.ConfidenceDirect,
				SegmentURI:   seg.URI,
				SegmentIndex: i,
				PacketOffset: -1,
				PacketIndex:  -1,
				Detail:       err.Error(),
				Source:       "runner.scan",
			})
			continue
		}

		fillProbeRecord(rec, res, timelineCursor)
		allGaps = append(allGaps, res.KeyframeIntervalsTicks...)
		attachTimeline(res.Issues, rec.TimelineStartMs)
		idx.Issues = append(idx.Issues, res.Issues...)
		recordFirstBad(out, &badOnce, res)
		advanceTimeline(unwapper, seg, res, &timelineCursor)
		rec.State = model.StateScanned
	}

	out.DriftPPM = unwapper.DriftPPM()
	idx.DriftPPM = out.DriftPPM
	out.KeyframeP95Ms = percentile95Ticks(allGaps)
	propagateBoundaries(idx)

	if err := idx.Save(indexPath); err != nil {
		return nil, err
	}
	out.Issues = idx.Issues
	return out, nil
}

func fillProbeRecord(rec *index.SegmentRecord, res *probe.SegmentResult, cursor int64) {
	rec.Packets = res.Packets
	rec.FirstPTS = res.FirstPTS
	rec.LastPTS = res.LastPTS
	rec.KeyframeCount = len(res.KeyframeTimelineTicks)
	rec.P95GapMillis = res.Percentile95()
	rec.MeasuredMillis = clock.TicksToMillis(res.MeasuredDurationTicks)
	rec.Issues = append(rec.Issues, res.Issues...)
}

func attachTimeline(issues []model.Issue, baseMs int64) {
	for i := range issues {
		if issues[i].TimelineMillis == 0 {
			issues[i].TimelineMillis = baseMs
		}
	}
}

func recordFirstBad(out *ScanResult, once *sync.Once, res *probe.SegmentResult) {
	for _, is := range res.Issues {
		if is.PacketOffset < 0 || !isPacketDamage(is.Class) {
			continue
		}
		once.Do(func() {
			out.FirstBad = &model.FirstBadPacket{
				SegmentURI:   is.SegmentURI,
				SegmentIndex: is.SegmentIndex,
				PacketOffset: is.PacketOffset,
				PacketIndex:  is.PacketIndex,
				Class:        is.Class,
			}
		})
		return
	}
}

func isPacketDamage(c model.IssueClass) bool {
	return c == model.IssueBadSync || c == model.IssueTruncatedPacket ||
		c == model.IssueContinuity
}

// advanceTimeline moves the shared cursor using the measured PTS span and feeds
// the drift observer with observed-vs-nominal deltas.
func advanceTimeline(u *clock.Unwapper, seg *manifest.Segment, res *probe.SegmentResult, cursor *int64) {
	nominal := clock.SecondsToTicks(seg.DurationSeconds)
	observed := res.MeasuredDurationTicks
	if observed > 0 {
		u.AddDriftObservation(observed, nominal)
		*cursor += observed
	} else {
		*cursor += nominal
	}
}

func percentile95Ticks(gaps []int64) int64 {
	if len(gaps) == 0 {
		return 0
	}
	sorted := append([]int64(nil), gaps...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j-1] > sorted[j]; j-- {
			sorted[j-1], sorted[j] = sorted[j], sorted[j-1]
		}
	}
	idx := len(sorted) * 95 / 100
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return clock.TicksToMillis(sorted[idx])
}

// hashSegment computes the SHA-256 of a segment file in bounded memory.
func hashSegment(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
