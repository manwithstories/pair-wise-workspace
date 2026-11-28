package main

import (
	"fmt"
	"os"

	"pairflow/internal/pipeline"
	"pairflow/internal/report"
	"pairflow/internal/subtitle"
	"pairflow/internal/timeline"
)

func printDelivery(m *report.Manifest, res pipeline.Result, out string, hits, misses int) {
	fmt.Printf("frames=%d\n", m.Stats.Frames)
	fmt.Printf("cues=%d truncated_cues=%d\n", m.CueCount, m.Truncated)
	fmt.Printf("target_bps=%d\n", m.Bitrate.TargetBPS)
	fmt.Printf("actual_bps=%d\n", m.Bitrate.ActualBPS)
	fmt.Printf("delta_pct=%.2f\n", m.Bitrate.DeltaPct)
	fmt.Printf("clipped=%d\n", m.Stats.Clipped)
	fmt.Printf("changed_pixels=%d\n", m.Stats.ChangedPixels)
	fmt.Printf("manifest_skew_ticks=%d\n", m.Alignment.ManifestSkewTicks)
	fmt.Printf("peak_buffer_bytes=%d\n", res.PeakBuffer)
	fmt.Printf("frame_sha256=%s\n", m.Stats.FirstFrameSHA)
	fmt.Printf("cache_hits=%d cache_misses=%d\n", hits, misses)
	fmt.Printf("out=%s\n", out)
}

func printFault(err error) {
	fmt.Fprintf(os.Stderr, "error: %s\n", err.Error())
}

func printFaults(errs []error) {
	for _, e := range errs {
		printFault(e)
	}
}

// allCues flattens composed tracks in composition order, keeping the
// normalized cue payload for the VTT writer.
func allCues(tracks []timeline.Track) []subtitle.Cue {
	var out []subtitle.Cue
	for _, t := range tracks {
		out = append(out, t.Cues...)
	}
	return out
}

// payloadOf serializes parsed cues into a stable cache payload.
func payloadOf(cues []subtitle.Cue) []byte {
	var b []byte
	for _, c := range cues {
		b = append(b, []byte(fmt.Sprintf("%d|%d|%d|%s|%d\n",
			c.Index, c.Start, c.End, c.Text, c.SourceLine))...)
	}
	return b
}
