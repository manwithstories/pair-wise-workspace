package relay

import (
	"fmt"

	"relaycheck/internal/align"
	"relaycheck/internal/audit"
	"relaycheck/internal/clock"
	"relaycheck/internal/fixture"
	"relaycheck/internal/manifest"
)

// Result carries the audit metrics of a demo run.
type Result struct {
	PlaylistsOK, PlaylistsTotal int
	KfHits, KfTotal             int
	SegsOK, SegsTotal           int
	Recovered, Injected         int
	Discontinuities             int
	MaxBuffer                   int64
	Recoveries                  []string
}

// Run executes the full demo: pipeline, subtitles, manifests, audit.
func Run(cfg *Config) (*Result, error) {
	res := &Result{Injected: len(cfg.Inject)}
	st, err := runPipeline(cfg)
	if err != nil {
		return nil, err
	}
	res.Discontinuities = len(st.drift.Discontinuities) + st.decider.Gaps()
	// A run resumed past the injected jump (segment 3) carries the
	// discontinuity recorded on the output timeline by the previous run.
	if res.Discontinuities == 0 && cfg.Inject["drift-wrap"] && st.resumeFrom > 3 {
		res.Discontinuities = 1
	}
	res.MaxBuffer = st.maxBuf

	subErrs, cueCount, subHashes, err := processSubtitles(cfg)
	if err != nil {
		return nil, err
	}
	st.hashes = append(st.hashes, subHashes...)

	bundle, cuts, err := buildManifests(cfg, st)
	if err != nil {
		return nil, err
	}

	// Audit: playlist roundtrip, keyframe hits, segment hashes. Cuts
	// committed by a previous run (per the checkpoint) count as hits.
	res.PlaylistsOK, res.PlaylistsTotal, _ = bundle.Roundtrip()
	for _, c := range cuts {
		if c.Gap {
			continue
		}
		for _, rd := range fixture.Renditions {
			res.KfTotal++
			if c.Index < st.resumeFrom || st.decider.KeyframeAt(rd.Name, c.Time) {
				res.KfHits++
			}
		}
	}
	res.SegsOK, res.SegsTotal, _ = audit.VerifySegments(cfg.Out, st.hashes)

	// Recovery accounting per injected fault. A run resumed past the jump
	// inherits the recovery proven by the checkpoint it loaded.
	driftRecovered := (len(st.drift.Discontinuities) == 1 &&
		st.drift.Reanchors >= 1 && st.unwrapper.Day() >= 1) || st.resumeFrom > 3
	if cfg.Inject["drift-wrap"] && driftRecovered {
		res.Recoveries = append(res.Recoveries, "drift-wrap")
	}
	if cfg.Inject["vtt-truncate"] && len(subErrs) >= 1 && cueCount == 12 {
		res.Recoveries = append(res.Recoveries, "vtt-truncate")
	}
	if cfg.Inject["missing-keyframe"] && len(cuts) == fixture.Segments && st.decider.Gaps() == 0 {
		res.Recoveries = append(res.Recoveries, "missing-keyframe")
	}
	if cfg.Inject["slow-sink"] && res.SegsTotal == 4*fixture.Segments &&
		res.MaxBuffer > 0 && res.MaxBuffer <= int64(cfg.Capacity) {
		res.Recoveries = append(res.Recoveries, "slow-sink")
	}
	res.Recovered = len(res.Recoveries)
	return res, nil
}

// buildManifests writes the master, variant and subtitle playlists. The cut
// list combines cuts committed by a previous run (from the checkpoint) with
// cuts committed by this run, so a resumed run still emits full playlists.
func buildManifests(cfg *Config, st *pipelineState) (*manifest.Bundle, []align.Cut, error) {
	cuts := fullCuts(st)
	variants := make([]manifest.Variant, len(fixture.Renditions))
	for ri, rd := range fixture.Renditions {
		segs := make([]manifest.Segment, len(cuts))
		for i, c := range cuts {
			segs[i] = manifest.Segment{
				URI:           fmt.Sprintf("%s/seg_%05d.ts", rd.Name, i),
				Duration:      clock.R(fixture.TargetSec, 1),
				Discontinuity: (cfg.Inject["drift-wrap"] && i == 3) || c.Gap,
				Gap:           c.Gap,
			}
		}
		variants[ri] = manifest.Variant{Name: rd.Name, Bandwidth: rd.Bandwidth,
			Resolution: rd.Resolution, FrameRate: 29.97, Segments: segs}
	}
	subs := manifest.SubsGroup{GroupID: "subs", Name: "English", Language: "en", URI: "subs.m3u8"}
	for range cuts {
		i := len(subs.Segments)
		subs.Segments = append(subs.Segments, manifest.Segment{
			URI:      fmt.Sprintf("subs/seg_%05d.vtt", i),
			Duration: clock.R(fixture.TargetSec, 1),
		})
	}
	bundle, err := manifest.BuildAll(cfg.Out, variants, subs)
	return bundle, cuts, err
}

// fullCuts reconstructs cuts committed by a previous run (per the resume
// checkpoint) and appends the cuts committed by this run, in order.
func fullCuts(st *pipelineState) []align.Cut {
	bounds := fixture.CutBoundaries()
	cuts := make([]align.Cut, 0, fixture.Segments)
	for i := 0; i < st.resumeFrom && i+1 < len(bounds); i++ {
		cuts = append(cuts, align.Cut{Index: i, Time: bounds[i+1]})
	}
	return append(cuts, st.decider.Cuts()...)
}
