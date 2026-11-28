package main

import (
	"os"
	"path/filepath"

	"relay/internal/clock"
	"relay/internal/pipeline"
	"relay/internal/sample"
	"relay/internal/source"
)

// generateWithFaults builds the full healthy workload and overrides the
// planned frames with fault-injected variants. Input-layer faults land on
// the main track; the wide demo hold windows let neighboring frames cover
// the gaps without aborting the timeline.
func generateWithFaults(cfg sample.Config, plan injectPlan) ([]sample.Asset, []clock.BadCase) {
	var assets []sample.Asset
	var bad []clock.BadCase
	isFault := func(tr, seq int64) sample.Fault {
		switch {
		case tr == plan.trunc[0] && seq == plan.trunc[1]:
			return sample.FaultTruncation
		case tr == plan.crc[0] && seq == plan.crc[1]:
			return sample.FaultCRC
		case tr == plan.digest[0] && seq == plan.digest[1]:
			return sample.FaultDigest
		default:
			return sample.FaultNone
		}
	}
	for tr := int64(0); tr < int64(cfg.Tracks); tr++ {
		name := demoTrackName(tr)
		for seq := int64(0); seq < cfg.Frames; seq++ {
			fault := sample.FaultNone
			if name == "main" {
				fault = isFault(tr, seq)
			}
			a := sample.GenerateFrame(cfg, tr, seq, fault)
			a.Rec.Track = name
			a.Rec.Path = filepath.Join(name, filepath.Base(a.Rec.Path))
			assets = append(assets, a)
		}
	}
	return assets, bad
}

// validateFixtures runs every materialized frame through the source
// verifier and collects located bad cases. Healthy frames are returned to
// the caller implicitly via assets (their records already match bytes).
func validateFixtures(root string, assets []sample.Asset, bad []clock.BadCase) []clock.BadCase {
	for _, a := range assets {
		if a.Fault == sample.FaultNone {
			continue
		}
		abs := filepath.Join(root, filepath.FromSlash(a.Rec.Path))
		_, bc := source.VerifyFile(a.Rec, abs)
		if bc != nil {
			bad = append(bad, *bc)
		}
	}
	return bad
}

// ingestHealthy feeds every non-faulty frame to the engine. Faulty frames
// are skipped so the timeline falls back to hold-window reuse.
func ingestHealthy(eng *pipeline.Engine, assets []sample.Asset) error {
	for _, a := range assets {
		if a.Fault != sample.FaultNone {
			continue
		}
		if !consumedTracks[a.Rec.Track] {
			continue
		}
		in := pipeline.FrameInput{
			Ref:    a.Rec.Ref(),
			PTS:    a.Rec.PTS,
			Rate:   a.Rec.Timebase,
			Digest: a.Rec.SHA256,
			PNG:    a.PNG,
		}
		if err := eng.Observe(in); err != nil {
			return err
		}
	}
	return nil
}

// tamperCacheBlob appends bytes to a specific cached PNG identified by its
// cache id, exercising the cache content-rewrite fault class on a frame the
// resume engine is guaranteed to read. A no-op fallback handles a missing
// blob so non-cache injection modes stay unaffected.
func tamperCacheBlob(dir, cacheID string) {
	p := filepath.Join(dir, cacheID+".png")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write([]byte{0xDE, 0xAD, 0xBE, 0xEF})
}

// mergeInputBadCases folds input-layer and cache bad cases into one report
// with frame-location and truncation-offset statistics.
func mergeInputBadCases(rep pipeline.Report, all []clock.BadCase) pipeline.Report {
	located := 0
	truncNoOffset := 0
	for _, bc := range all {
		if bc.FrameLoc || bc.Phase == clock.PhaseCache {
			located++
		}
		if bc.Kind == clock.KindTruncation && bc.Offset < 0 {
			truncNoOffset++
		}
	}
	// Engine-reported cache faults already counted; recompute totals.
	rep.BadCases = len(all)
	rep.FrameLocated = itoa2(located) + "/" + itoa2(len(all))
	rep.TruncOffsetErrs = truncNoOffset
	return rep
}

func demoTrackName(tr int64) string {
	switch tr {
	case 0:
		return "main"
	case 1:
		return "logo"
	case 2:
		return "backup"
	default:
		return "extra"
	}
}

// consumedTracks is the set of tracks the demo composition actually reads;
// additional generated tracks (e.g. backup with 3 tracks) are validated as
// inputs but not fed to the two-layer timeline.
var consumedTracks = map[string]bool{"main": true, "logo": true}

func itoa2(v int) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}
