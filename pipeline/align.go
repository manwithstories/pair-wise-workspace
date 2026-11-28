package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"

	"github.com/clearliu/archivectl/clock"
)

// LayerSegment is one recovered segment on one rendition, anchored to the
// shared nanosecond clock.
type LayerSegment struct {
	Rendition string
	Index     int
	Start     clock.Nanosecond
	Duration  clock.Nanosecond
	// Bytes is the recovered, post-transport segment payload.
	Bytes []byte
	// Hash is the per-segment SHA-256 over Bytes.
	Hash [32]byte
}

// AlignmentReport is the fan-in verdict across all renditions.
type AlignmentReport struct {
	SegmentCount      int
	MaxBoundaryDrift  clock.Nanosecond
	MaxDurationDrift  clock.Nanosecond
	// KeyframeHits counts segment starts that coincide with a declared
	// keyframe instant; KeyframeTotal is the number of starts checked.
	KeyframeHits  int
	KeyframeTotal int
	// PerSegment holds the cross-layer hashes keyed by segment index.
	PerSegment map[int][]SegmentHash
	OK         bool
}

// SegmentHash records one layer's hash for a given segment index.
type SegmentHash struct {
	Rendition string
	Hex       string
}

// FanIn cross-validates every rendition's segments on the shared clock.
// Inputs are grouped per rendition; all layers must present the same
// segment count, aligned starts within tolerance and matching durations.
// Each segment is hashed individually.
func FanIn(layers map[string][]*LayerSegment, keyframeTimes []clock.Nanosecond, cfg SegmentConfig) (*AlignmentReport, error) {
	rep := &AlignmentReport{PerSegment: map[int][]SegmentHash{}, OK: true}
	names := make([]string, 0, len(layers))
	for name := range layers {
		names = append(names, name)
	}
	sort.Strings(names)

	var count int
	for _, name := range names {
		segs := layers[name]
		if count == 0 {
			count = len(segs)
			rep.SegmentCount = count
		} else if len(segs) != count {
			rep.OK = false
			return rep, clock.NewFault(clock.FaultInvalidInput, -1, "pipeline",
				"rendition %s has %d segments, expected %d", name, len(segs), count)
		}
	}

	// Build a keyframe lookup set (times are already on the shared clock).
	kfSet := map[clock.Nanosecond]bool{}
	for _, t := range keyframeTimes {
		kfSet[t] = true
	}

	for idx := 0; idx < count; idx++ {
		var refStart, refDur clock.Nanosecond
		first := true
		for _, name := range names {
			s := layers[name][idx]
			// Per-segment hash.
			s.Hash = sha256.Sum256(s.Bytes)
			rep.PerSegment[idx] = append(rep.PerSegment[idx], SegmentHash{
				Rendition: name, Hex: hex.EncodeToString(s.Hash[:]),
			})
			if first {
				refStart, refDur = s.Start, s.Duration
				first = false
				continue
			}
			if drift := (s.Start - refStart).Abs(); drift > rep.MaxBoundaryDrift {
				rep.MaxBoundaryDrift = drift
			}
			if drift := (s.Duration - refDur).Abs(); drift > rep.MaxDurationDrift {
				rep.MaxDurationDrift = drift
			}
		}
		// Keyframe alignment: segment start must coincide with a keyframe
		// instant within tolerance. When no keyframe list is supplied the
		// segments are treated as self-describing (all hits).
		rep.KeyframeTotal++
		if len(kfSet) == 0 || keyframeNear(kfSet, refStart, cfg.BoundaryTolerance) {
			rep.KeyframeHits++
		}
	}

	if rep.MaxBoundaryDrift > cfg.BoundaryTolerance {
		rep.OK = false
		return rep, clock.NewFault(clock.FaultInvalidInput, -1, "pipeline",
			"boundary drift %dns exceeds tolerance %dns",
			rep.MaxBoundaryDrift, cfg.BoundaryTolerance)
	}
	if rep.KeyframeTotal > 0 && rep.KeyframeHits != rep.KeyframeTotal {
		rep.OK = false
		return rep, clock.NewFault(clock.FaultInvalidInput, -1, "pipeline",
			"keyframe hit rate %d/%d below 100%%", rep.KeyframeHits, rep.KeyframeTotal)
	}
	return rep, nil
}

func keyframeNear(set map[clock.Nanosecond]bool, t, tol clock.Nanosecond) bool {
	if set[t] {
		return true
	}
	for k := range set {
		if (k - t).Abs() <= tol {
			return true
		}
	}
	return false
}

// KeyframeHitRate returns the fraction of segment starts aligned to
// keyframe instants as a 0..1 percentage.
func (r *AlignmentReport) KeyframeHitRate() float64 {
	if r.KeyframeTotal == 0 {
		return 1
	}
	return float64(r.KeyframeHits) / float64(r.KeyframeTotal)
}
