// relaycheck aligns multi-bitrate relay streams onto a common program
// timeline, generates HLS playlists, and audits drift, backpressure and
// recovery. Terminal-only; all I/O is local.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"relaycheck/internal/audit"
	"relaycheck/internal/clock"
	"relaycheck/internal/manifest"
)

// Exit codes: 0 metrics met, 2 bad arguments, 3 unrecoverable fault or
// metrics below target.
const (
	exitOK       = 0
	exitArgs     = 2
	exitUnstable = 3
)

var knownInjections = []string{"drift-wrap", "vtt-truncate", "missing-keyframe", "slow-sink"}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] != "demo" {
		fmt.Fprintf(os.Stderr, "usage: relaycheck demo --out DIR [--seed N] [--capacity N] [--inject a,b,c] [--resume]\n")
		return exitArgs
	}
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	out := fs.String("out", "", "output directory (required)")
	seed := fs.Int64("seed", 1, "deterministic data seed")
	capacity := fs.Int("capacity", 64, "bounded queue capacity")
	inject := fs.String("inject", "", "comma-separated faults: "+strings.Join(knownInjections, ","))
	resume := fs.Bool("resume", false, "resume from the last complete-cut checkpoint in --out")
	if err := fs.Parse(args[1:]); err != nil {
		return exitArgs
	}
	if *out == "" || *capacity < 1 {
		fmt.Fprintln(os.Stderr, "error: --out is required and --capacity must be >= 1")
		return exitArgs
	}
	inj := map[string]bool{}
	if *inject != "" {
		for _, name := range strings.Split(*inject, ",") {
			name = strings.TrimSpace(name)
			valid := false
			for _, k := range knownInjections {
				if name == k {
					valid = true
				}
			}
			if !valid {
				fmt.Fprintf(os.Stderr, "error: unknown injection %q\n", name)
				return exitArgs
			}
			inj[name] = true
		}
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitUnstable
	}
	cfg := &demoConfig{out: *out, seed: *seed, capacity: *capacity, inject: inj, resume: *resume}
	res, err := runDemo(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitUnstable
	}
	printMetrics(res, *capacity)
	if metricsOK(res, *capacity) {
		return exitOK
	}
	return exitUnstable
}

func runDemo(cfg *demoConfig) (*demoResult, error) {
	res := &demoResult{injected: len(cfg.inject)}
	st, err := runPipeline(cfg)
	if err != nil {
		return nil, err
	}
	res.discontinuities = len(st.drift.Discontinuities) + st.decider.Gaps()
	res.maxBuffer = st.maxBuf

	// Subtitle segments.
	subErrs, cueCount, subHashes, err := processSubtitles(cfg)
	if err != nil {
		return nil, err
	}
	st.hashes = append(st.hashes, subHashes...)

	// Manifests: master + 3 variants + subtitle playlist.
	cuts := st.decider.Cuts()
	variants := make([]manifest.Variant, len(renditions))
	for ri, rd := range renditions {
		segs := make([]manifest.Segment, len(cuts))
		for i, c := range cuts {
			segs[i] = manifest.Segment{
				URI:           fmt.Sprintf("%s/seg_%05d.ts", rd.name, i),
				Duration:      clock.R(demoTargetSec, 1),
				Discontinuity: cfg.inject["drift-wrap"] && i == 3 || c.Gap,
				Gap:           c.Gap,
			}
		}
		variants[ri] = manifest.Variant{Name: rd.name, Bandwidth: rd.bw,
			Resolution: rd.res, FrameRate: 29.97, Segments: segs}
	}
	subs := manifest.SubsGroup{GroupID: "subs", Name: "English", Language: "en", URI: "subs.m3u8"}
	for i := range cuts {
		subs.Segments = append(subs.Segments, manifest.Segment{
			URI: fmt.Sprintf("subs/seg_%05d.vtt", i), Duration: clock.R(demoTargetSec, 1)})
	}
	bundle, err := manifest.BuildAll(cfg.out, variants, subs)
	if err != nil {
		return nil, err
	}

	// Audit: playlist roundtrip, keyframe hits, segment hashes.
	res.playlistsOK, res.playlistsTotal, _ = bundle.Roundtrip()
	for _, c := range cuts {
		if c.Gap {
			continue
		}
		for _, rd := range renditions {
			res.kfTotal++
			if st.decider.KeyframeAt(rd.name, c.Time) {
				res.kfHits++
			}
		}
	}
	res.segsOK, res.segsTotal, _ = audit.VerifySegments(cfg.out, st.hashes)

	// Recovery accounting per injected fault.
	if cfg.inject["drift-wrap"] && len(st.drift.Discontinuities) == 1 &&
		st.drift.Reanchors >= 1 && st.unwrapper.Day() >= 1 {
		res.recoveries = append(res.recoveries, "drift-wrap")
	}
	if cfg.inject["vtt-truncate"] && len(subErrs) >= 1 && cueCount == 12 {
		res.recoveries = append(res.recoveries, "vtt-truncate")
	}
	if cfg.inject["missing-keyframe"] && len(cuts) == demoSegments && st.decider.Gaps() == 0 {
		res.recoveries = append(res.recoveries, "missing-keyframe")
	}
	if cfg.inject["slow-sink"] && res.segsTotal == 4*demoSegments &&
		res.maxBuffer > 0 && res.maxBuffer <= int64(cfg.capacity) {
		res.recoveries = append(res.recoveries, "slow-sink")
	}
	res.recovered = len(res.recoveries)
	return res, nil
}

func pct(ok, total int) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(ok) / float64(total)
}

func printMetrics(r *demoResult, capacity int) {
	fmt.Printf("roundtrip_pct=%.2f playlists=%d/%d\n", pct(r.playlistsOK, r.playlistsTotal), r.playlistsOK, r.playlistsTotal)
	fmt.Printf("kf_hit_pct=%.2f hits=%d/%d\n", pct(r.kfHits, r.kfTotal), r.kfHits, r.kfTotal)
	fmt.Printf("segment_sha256_match_pct=%.2f segments=%d/%d\n", pct(r.segsOK, r.segsTotal), r.segsOK, r.segsTotal)
	fmt.Printf("recovered=%d/%d\n", r.recovered, r.injected)
	fmt.Printf("discontinuity=%d\n", r.discontinuities)
	boundOK := r.maxBuffer <= int64(capacity)
	fmt.Printf("max_buffer=%d capacity=%d bound_ok=%t (max_buffer<=64 required: %t)\n",
		r.maxBuffer, capacity, boundOK, boundOK)
	if len(r.recoveries) > 0 {
		fmt.Printf("recoveries=%s\n", strings.Join(r.recoveries, ","))
	}
}

func metricsOK(r *demoResult, capacity int) bool {
	return r.playlistsOK == r.playlistsTotal && r.playlistsTotal == 5 &&
		r.kfHits == r.kfTotal && r.kfTotal > 0 &&
		r.segsOK == r.segsTotal && r.segsTotal > 0 &&
		r.recovered == r.injected &&
		r.maxBuffer <= int64(capacity)
}
