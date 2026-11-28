// Package pipeline wires the subsystems into one resumable run: it
// validates inputs, drives timeline selection and rendering, consults the
// content cache, and commits each output frame through the checkpoint.
// Every output frame carries a provenance record linking it back to the
// exact source digests and composition parameters that produced it.
package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"

	"relay/internal/clock"
	"relay/internal/store"
	"relay/internal/timeline"
)

// Provenance is the full ancestry of one output frame, persisted so a
// reviewer can reconstruct why a frame contains exactly those pixels.
type Provenance struct {
	OutputIndex  int64    `json:"output_index"`
	PTSMS        int64    `json:"pts_ms"`
	Params       string   `json:"params"`
	SourceDigests []string `json:"source_digests"` // sorted, one per layer
	LayerTracks  []string `json:"layer_tracks"`
	HeldTracks   []string `json:"held_tracks"`
	UpstreamIDs  []string `json:"upstream_ids"` // provenance IDs of source frames
}

// ID is the content-based provenance identifier folded into cache keys and
// the result manifest.
func (p Provenance) ID() string {
	cp := p
	sort.Strings(cp.SourceDigests)
	sort.Strings(cp.UpstreamIDs)
	h := sha256.New()
	write := func(s string) { h.Write([]byte(s)); h.Write([]byte{0}) }
	write(p.Params)
	for _, d := range cp.SourceDigests {
		write(d)
	}
	for _, u := range cp.UpstreamIDs {
		write(u)
	}
	var buf [8]byte
	for _, v := range []int64{p.OutputIndex, p.PTSMS} {
		for i := 7; i >= 0; i-- {
			buf[i] = byte(v)
			v >>= 8
		}
		h.Write(buf[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// buildProvenance assembles ancestry from a resolved plan and its layers.
func buildProvenance(plan *timeline.Plan, layers []timeline.LayerSpec, upstream []string) Provenance {
	pr := Provenance{
		OutputIndex: plan.Index,
		PTSMS:       plan.PTSMS,
		Params:      timeline.CanonicalParams(plan.CanvasW, plan.CanvasH, layers),
	}
	for _, l := range plan.Layers {
		pr.SourceDigests = append(pr.SourceDigests, l.Digest)
		pr.LayerTracks = append(pr.LayerTracks, l.Spec.Track)
		if l.Held {
			pr.HeldTracks = append(pr.HeldTracks, l.Spec.Track)
		}
	}
	pr.UpstreamIDs = append(pr.UpstreamIDs, upstream...)
	sort.Strings(pr.SourceDigests)
	return pr
}

// cacheKeyFor binds a provenance record to a store cache key. The source
// digest field is the combined hash of all layer inputs so any single
// layer change invalidates the entry.
func cacheKeyFor(pr Provenance) store.CacheKey {
	h := sha256.New()
	for _, d := range pr.SourceDigests {
		h.Write([]byte(d))
	}
	combined := hex.EncodeToString(h.Sum(nil))
	return store.CacheKey{
		SourceDigest: combined,
		Params:       pr.Params,
		Upstream:     append([]string(nil), pr.UpstreamIDs...),
	}
}

// badResult converts a clock error into a reportable frame result for the
// run summary without aborting soft (hold-window) faults.
func badResult(err *clock.Error, idx int64) clock.BadCase {
	return *clock.NewBadCase(err, "", false)
}
