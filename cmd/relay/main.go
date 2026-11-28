// Command relay is the terminal acceptance adapter for the relay pipeline.
//
//	relay verify   run one end-to-end relay and print the metrics
//	relay generate write a deterministic PCM WAV fixture
//	relay damage   write the damaged WAV scenarios used by verification
//
// Exit codes: 0 all invariants hold, 2 bad arguments or unsupported format,
// 3 a boundary, hash, clock or recovery invariant failed.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"relay/internal/fault"
	"relay/internal/fixture"
	"relay/internal/pipeline"
)

const usage = `relay - edge relay acceptance adapter

usage:
  relay verify   [--seed N] [--chunks N] [--fault-profile NAME] [--manifest PATH] [--source PATH]
  relay generate [--seed N] [--chunks N] [--rate HZ] [--bits 16|24|32] [--channels N] [--out PATH]
  relay damage   [--seed N] [--chunks N] [--out-dir DIR]

fault profiles: ` + "all none dup reorder burst bandwidth" + `

exit codes: 0 ok, 2 usage/format, 3 invariant failure
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "verify":
		return cmdVerify(args[1:])
	case "generate":
		return cmdGenerate(args[1:])
	case "damage":
		return cmdDamage(args[1:])
	case "-h", "--help", "help":
		fmt.Print(usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

func grace(err error) int {
	fmt.Fprintln(os.Stderr, "error:", err)
	if code := fault.ExitCode(err); code != 0 {
		return code
	}
	return 1
}

func cmdVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	seed := fs.Int64("seed", 731, "deterministic seed")
	chunks := fs.Int("chunks", 4096, "relay segments (100 ms each)")
	profile := fs.String("fault-profile", "all", "fault profile: "+strings.Join(pipeline.ValidProfiles(), ","))
	manifest := fs.String("manifest", "", "manifest output path")
	source := fs.String("source", "", "source WAV path (default: self-generated fixture)")
	layout := fs.String("layout", "", "output channel layout (default: matches source channels)")
	volume := fs.Float64("silence-fill", 0, "value written to unmapped channels")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if *chunks < 1 {
		fmt.Fprintf(os.Stderr, "invalid --chunks %d\n", *chunks)
		return 2
	}
	validProfile := false
	for _, p := range pipeline.ValidProfiles() {
		if p == *profile {
			validProfile = true
		}
	}
	if !validProfile {
		fmt.Fprintf(os.Stderr, "invalid --fault-profile %q\n", *profile)
		return 2
	}
	if *manifest != "" {
		if err := checkWritable(*manifest); err != nil {
			return grace(err)
		}
	}
	cfg := pipeline.Config{
		Seed:         *seed,
		FaultProfile: *profile,
		Manifest:     *manifest,
		Layout:       splitLayout(*layout),
		SilenceFill:  *volume,
	}

	var srcPath string
	if *source != "" {
		srcPath = *source
	} else {
		dir, err := os.MkdirTemp("", "relay-verify-*")
		if err != nil {
			return grace(err)
		}
		defer os.RemoveAll(dir)
		srcPath = filepath.Join(dir, "source.wav")
		// Source frames needed for exactly chunks*100 ms of 48 kHz relay
		// output. The resampler preserves the clock-derived frame count, so
		// this yields exactly chunks keyframe intervals.
		frames := *chunks * 4410
		spec := fixture.DefaultSpec(*seed, frames)
		if err := fixture.Write(srcPath, spec); err != nil {
			return grace(err)
		}
	}

	res, err := pipeline.Run(cfg, srcPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify: %v\n", err)
		return fault.ExitCode(err)
	}

	fmt.Printf("clean roundtrip_rate=%.4f keyframe_index_hit=%.4f segment_hash_match=%.4f segments=%d\n",
		res.RoundtripRate, res.KeyframeHit, res.HashMatch, res.Segments)
	fmt.Printf("recover fec_recovered=%d boundary_mismatch=%d anchors=%d\n",
		res.FECRecovered, res.BoundaryMiss, res.Anchors)

	summary, err := fixture.RunDamaged(*seed, filepath.Dir(srcPath))
	if err != nil {
		return grace(err)
	}
	fmt.Printf("damaged rejected=%d truncated=%d bad_align=%d clock_regression=%d\n",
		summary.Rejected, summary.Truncated, summary.BadAlign, summary.ClockRegression)
	if *manifest != "" {
		fmt.Printf("manifest path=%s segments=%d\n", *manifest, res.ManifestRows)
	}
	if msg := acceptance(res, summary); msg != "" {
		fmt.Fprintln(os.Stderr, "acceptance:", msg)
		return 3
	}
	return 0
}

// acceptance lists every metric that falls short of the documented bar.
func acceptance(res pipeline.Result, sum fixture.DamageSummary) string {
	var failures []string
	if res.HashMatch < 0.99999 {
		failures = append(failures, fmt.Sprintf("segment_hash_match=%.4f", res.HashMatch))
	}
	if res.KeyframeHit < 1 {
		failures = append(failures, fmt.Sprintf("keyframe_index_hit=%.4f", res.KeyframeHit))
	}
	if res.BoundaryMiss != 0 {
		failures = append(failures, fmt.Sprintf("boundary_mismatch=%d", res.BoundaryMiss))
	}
	if res.RoundtripRate < 0.99999 {
		failures = append(failures, fmt.Sprintf("roundtrip_rate=%.4f", res.RoundtripRate))
	}
	// The damaged scenario set is fixed: three rejected containers, of which
	// one is truncated and one has a bad block align, plus one clock
	// regression. Deviating means a classifier drifted.
	if sum.Rejected != 3 || sum.Truncated != 1 || sum.BadAlign != 1 || sum.ClockRegression != 1 {
		failures = append(failures, fmt.Sprintf("damaged classification rejected=%d truncated=%d bad_align=%d clock_regression=%d",
			sum.Rejected, sum.Truncated, sum.BadAlign, sum.ClockRegression))
	}
	if len(failures) == 0 {
		return ""
	}
	return strings.Join(failures, " ")
}

func cmdGenerate(args []string) int {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	seed := fs.Int64("seed", 731, "deterministic seed")
	chunks := fs.Int("chunks", 4096, "100 ms segments")
	rate := fs.Int("rate", 44100, "sample rate")
	bits := fs.Int("bits", 16, "bit depth (16/24/32)")
	channels := fs.Int("channels", 2, "channel count (1..8)")
	out := fs.String("out", "", "output WAV path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *out == "" {
		fmt.Fprintln(os.Stderr, "--out is required")
		return 2
	}
	if *chunks < 1 {
		fmt.Fprintf(os.Stderr, "invalid --chunks %d\n", *chunks)
		return 2
	}
	spec := fixture.Spec{Seed: *seed, SampleRate: *rate, BitDepth: *bits, Channels: *channels,
		Frames: *chunks * *rate / 10, Amplitude: 0.35, Frequency: 440}
	if err := fixture.Write(*out, spec); err != nil {
		return grace(err)
	}
	fmt.Printf("generated path=%s rate=%d bits=%d channels=%d frames=%d\n", *out, *rate, *bits, *channels, spec.Frames)
	return 0
}

func cmdDamage(args []string) int {
	fs := flag.NewFlagSet("damage", flag.ContinueOnError)
	seed := fs.Int64("seed", 731, "deterministic seed")
	dir := fs.String("out-dir", "", "output directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "--out-dir is required")
		return 2
	}
	if _, err := os.Stat(*dir); err != nil {
		fmt.Fprintf(os.Stderr, "output directory %q is not usable: %v\n", *dir, err)
		return 2
	}
	sum, err := fixture.RunDamaged(*seed, *dir)
	if err != nil {
		return grace(err)
	}
	fmt.Printf("damaged rejected=%d truncated=%d bad_align=%d clock_regression=%d\n",
		sum.Rejected, sum.Truncated, sum.BadAlign, sum.ClockRegression)
	return 0
}

func checkWritable(path string) error {
	if path == "" {
		return fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "verify.manifest", "empty manifest path")
	}
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		return fault.New(fault.ClassUsage, fault.CodeUnsafePath, "verify.manifest", "manifest path is a directory").WithPath(path)
	}
	dir := filepath.Dir(filepath.Clean(path))
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fault.New(fault.ClassUsage, fault.CodeUnsafePath, "verify.manifest", "manifest directory does not exist").WithPath(path)
	}
	return nil
}

func splitLayout(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
