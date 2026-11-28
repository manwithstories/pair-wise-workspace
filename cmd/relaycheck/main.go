// relaycheck aligns multi-bitrate relay streams onto a common program
// timeline, generates HLS playlists, and audits drift, backpressure and
// recovery. Terminal-only; all I/O is local.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"relaycheck/internal/relay"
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
	cfg := &relay.Config{Out: *out, Seed: *seed, Capacity: *capacity, Inject: inj, Resume: *resume}
	res, err := relay.Run(cfg)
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

func pct(ok, total int) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(ok) / float64(total)
}

func printMetrics(r *relay.Result, capacity int) {
	fmt.Printf("roundtrip_pct=%.2f playlists=%d/%d\n", pct(r.PlaylistsOK, r.PlaylistsTotal), r.PlaylistsOK, r.PlaylistsTotal)
	fmt.Printf("kf_hit_pct=%.2f hits=%d/%d\n", pct(r.KfHits, r.KfTotal), r.KfHits, r.KfTotal)
	fmt.Printf("segment_sha256_match_pct=%.2f segments=%d/%d\n", pct(r.SegsOK, r.SegsTotal), r.SegsOK, r.SegsTotal)
	fmt.Printf("recovered=%d/%d\n", r.Recovered, r.Injected)
	fmt.Printf("discontinuity=%d\n", r.Discontinuities)
	boundOK := r.MaxBuffer <= int64(capacity)
	fmt.Printf("max_buffer=%d capacity=%d bound_ok=%t (max_buffer<=64 required: %t)\n",
		r.MaxBuffer, capacity, boundOK, boundOK)
	if len(r.Recoveries) > 0 {
		fmt.Printf("recoveries=%s\n", strings.Join(r.Recoveries, ","))
	}
}

func metricsOK(r *relay.Result, capacity int) bool {
	return r.PlaylistsOK == r.PlaylistsTotal && r.PlaylistsTotal == 5 &&
		r.KfHits == r.KfTotal && r.KfTotal > 0 &&
		r.SegsOK == r.SegsTotal && r.SegsTotal > 0 &&
		r.Recovered == r.Injected &&
		r.MaxBuffer <= int64(capacity)
}
