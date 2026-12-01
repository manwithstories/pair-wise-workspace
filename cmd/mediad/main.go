// Command mediad is the terminal entry point for the multi-camera live
// audio delivery pipeline. All operations are local and non-interactive.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"

	"mediad/internal/fixture"
	"mediad/internal/pipeline"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(pipeline.ExitGeneric)
	}
	var code int
	switch os.Args[1] {
	case "fixture":
		code = cmdFixture(os.Args[2:])
	case "run":
		code = cmdRun(os.Args[2:], false)
	case "resume":
		code = cmdRun(os.Args[2:], true)
	case "verify":
		code = cmdVerify(os.Args[2:])
	default:
		usage()
		code = pipeline.ExitGeneric
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: mediad <fixture|run|resume|verify> [flags]")
}

type flags struct {
	manifest, out, left, right string
	seed                       int64
	crashAfter                 string
}

func parseFlags(args []string) *flags {
	f := &flags{seed: 41}
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			i++
			return args[i]
		}
		switch a {
		case "--manifest":
			f.manifest = next()
		case "--out":
			f.out = next()
		case "--left":
			f.left = next()
		case "--right":
			f.right = next()
		case "--seed":
			fmt.Sscan(next(), &f.seed)
		case "--crash-after":
			f.crashAfter = next()
		}
	}
	return f
}

func cmdFixture(args []string) int {
	f := parseFlags(args)
	if f.out == "" {
		fmt.Fprintln(os.Stderr, "fixture requires --out")
		return pipeline.ExitGeneric
	}
	normal, damaged, err := fixture.Generate(f.out, f.seed)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fixture failed: %v\n", err)
		return pipeline.ExitGeneric
	}
	fmt.Printf("fixture_dir=%s\n", f.out)
	fmt.Printf("normal_manifest=%s\n", normal)
	fmt.Printf("damaged_manifest=%s\n", damaged)
	return pipeline.ExitOK
}

func cmdRun(args []string, resume bool) int {
	f := parseFlags(args)
	if f.manifest == "" || f.out == "" {
		fmt.Fprintln(os.Stderr, "run/resume require --manifest and --out")
		return pipeline.ExitGeneric
	}
	opts := pipeline.Options{CrashAfter: crashStage(f.crashAfter)}
	stats, code, err := pipeline.Run(f.manifest, f.out, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pipeline error: %v\n", err)
		if code == pipeline.ExitCrashInjected {
			fmt.Printf("crash_injected_stage=%s\n", f.crashAfter)
		}
		return code
	}
	// On a recovery run the pipeline measures the in-process redo window
	// (excluding process startup); a fresh run reports zero resume cost.
	resumeMS := stats.ResumeMS
	if !resume {
		resumeMS = 0
	}
	printStats(stats, resumeMS)
	if resume {
		fmt.Printf("resume_ms=%d\n", resumeMS)
	}
	return code
}

func crashStage(name string) string {
	switch name {
	case "probe":
		return "probe"
	case "edit":
		return "edit"
	case "audio":
		return "audio"
	case "final":
		return "final"
	default:
		return ""
	}
}

func printStats(s *pipeline.Stats, resumeMS int64) {
	fmt.Printf("sample_rate=%d\n", s.SampleRate)
	fmt.Printf("channels=%d\n", s.Channels)
	fmt.Printf("lufs=%.2f\n", s.LUFS)
	fmt.Printf("true_peak_dbtp=%.2f\n", s.TruePeakDBTP)
	fmt.Printf("sha256=%s\n", s.SHA256)
	fmt.Printf("damage_offset_bytes=%d\n", s.DamageOffsetBytes)
	fmt.Printf("damage_time_ms=%d\n", s.DamageTimeMS)
	fmt.Printf("locate_error_packets=%d\n", s.LocateErrorPackets)
	fmt.Printf("resume_ms=%d\n", resumeMS)
	fmt.Printf("silence_slots=%d\n", s.SilenceSlots)
	fmt.Printf("missing_audio_slots=%d\n", s.MissingAudioSlots)
	fmt.Printf("total_samples=%d\n", s.TotalSamples)
	fmt.Printf("duration_ms=%d\n", s.DurationMS)
}

func cmdVerify(args []string) int {
	f := parseFlags(args)
	if f.left == "" || f.right == "" {
		fmt.Fprintln(os.Stderr, "verify requires --left and --right")
		return pipeline.ExitGeneric
	}
	ls, err := pipeline.ReadStats(f.left)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify: %v\n", err)
		return pipeline.ExitGeneric
	}
	rs, err := pipeline.ReadStats(f.right)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify: %v\n", err)
		return pipeline.ExitGeneric
	}
	lh, err := fileSHA256(f.left + "/output.wav")
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify: %v\n", err)
		return pipeline.ExitGeneric
	}
	rh, err := fileSHA256(f.right + "/output.wav")
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify: %v\n", err)
		return pipeline.ExitGeneric
	}
	fmt.Printf("left_sha256=%s\n", lh)
	fmt.Printf("right_sha256=%s\n", rh)
	fmt.Printf("stats_sha256_match=%v\n", ls.SHA256 == rs.SHA256)
	fmt.Printf("wav_sha256_match=%v\n", lh == rh)
	fmt.Printf("sample_rate=%d channels=%d\n", rs.SampleRate, rs.Channels)
	if lh != rh || ls.SHA256 != rs.SHA256 {
		return pipeline.ExitGeneric
	}
	return pipeline.ExitOK
}

func fileSHA256(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}
