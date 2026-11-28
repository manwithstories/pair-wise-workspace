package main

import (
	"fmt"
	"path/filepath"

	"pairflow/internal/pipeline"
	"pairflow/internal/render"
	"pairflow/internal/report"
)

// cacheStep parses from source, records the derived cues in the cache and
// reports whether the lookup was a hit. With --cache-bust the stored payload
// is damaged on purpose, and the subsequent lookup must invalidate it rather
// than serve corrupt bytes; the source parse then recomputes the artifact.
func cacheStep(c *pipeline.Cache, path string, raw, payload []byte, bust bool) (bool, error) {
	lookup, err := c.Lookup(path, raw)
	if err != nil {
		return false, err
	}
	if lookup.Hit {
		return true, nil
	}
	key, serr := c.Store(path, raw, payload)
	if serr != nil {
		return false, serr
	}
	if bust {
		if cerr := c.CorruptPayload(key); cerr != nil {
			return false, cerr
		}
		if _, ierr := c.Lookup(path, raw); ierr != nil {
			fmt.Printf("cache_invalidated=%s reason=%v\n", shortName(path), ierr)
		}
	}
	return false, nil
}

// shortName is the basename used in terminal diagnostics.
func shortName(path string) string { return filepath.Base(path) }

func writeFrame(o demoOptions, r pipeline.Record) error {
	if _, derr := render.DecodePNG(r.PNG); derr != nil {
		return fmt.Errorf("decode frame %d: %w", r.Index, derr)
	}
	return render.WritePNG(pipeline.FramePath(o.Out, "frames", r.Index), r.PNG)
}

func buildManifest(o demoOptions, st *runState, res pipeline.Result) (*report.Manifest, []error) {
	return report.Build(report.BuildInput{
		Rate:          o.Rate,
		FrameTicks:    o.frameTicks(),
		TimelineTicks: o.timelineTicks(),
		Chunk:         o.Chunk,
		Sources:       st.sources,
		Tracks:        st.tracks,
		Frames:        res.Frames,
		VTT:           st.vtt.Data,
		VTTSkew:       st.vtt.SkewTicks,
		VTTCues:       st.vtt.CueCount,
		VTTCueFirst:   st.vtt.FirstTick,
		VTTCueLastEnd: st.vtt.LastEndTick,
		Truncated:     st.vtt.Truncated,
		TargetBPS:     o.TargetBPS,
		FramesDir:     "frames",
		ManifestPath:  "manifest.json",
		VTTName:       "track.vtt",
		PeakBuffer:    res.PeakBuffer,
		ClockSkew:     0,
	})
}
