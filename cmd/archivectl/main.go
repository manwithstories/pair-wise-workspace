// Command archivectl repairs and re-segments synthesized RTP/RTCP archives.
// It is a terminal-only tool: every action is selected by a subcommand and all
// results are printed as key=value lines that a reviewer can check.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asticode/go-astiav"

	"archivectl/internal/fixture"
	"archivectl/internal/manifest"
	"archivectl/internal/model"
	"archivectl/internal/pipeline"
)

const usage = `archivectl - RTP/RTCP archive repair and re-segmentation

Usage:
  archivectl synth  --case normal|damaged|resume --out FILE --duration 120s
                    [--drop N] [--reorder N] [--duplicate N] [--truncate-tail N]
  archivectl run    --input FILE --out DIR --target-bitrate BPS [--queue N]
                    [--stop-after-segment K] [--resume] [--segment-max 6s]
                    [--silence-threshold-dbfs -45] [--silence-min-ms 500]
  archivectl verify --manifest FILE [--segments-dir DIR]

Exit codes: 0 complete, 2 unrecoverable input, 75 paused at checkpoint, 1 error.
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return model.ExitInternal
	}
	switch args[0] {
	case "synth":
		return cmdSynth(args[1:])
	case "run":
		return cmdRun(args[1:])
	case "verify":
		return cmdVerify(args[1:])
	case "-h", "--help", "help":
		fmt.Print(usage)
		return model.ExitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", args[0], usage)
		return model.ExitInternal
	}
}

// durationFlag parses Go durations plus a bare seconds form.
type durationFlag struct{ d time.Duration }

func (f *durationFlag) String() string { return f.d.String() }
func (f *durationFlag) Set(s string) error {
	d, err := time.ParseDuration(s)
	if err != nil {
		// Accept a bare number of seconds.
		var secs float64
		if _, e2 := fmt.Sscanf(s, "%f", &secs); e2 != nil {
			return err
		}
		d = time.Duration(secs * float64(time.Second))
	}
	f.d = d
	return nil
}

func cmdSynth(args []string) int {
	fs := flag.NewFlagSet("synth", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	caseName := fs.String("case", "normal", "fixture case: normal, damaged or resume")
	out := fs.String("out", "", "output RTPF path")
	var dur durationFlag
	dur.d = 120 * time.Second
	fs.Var(&dur, "duration", "archive duration")
	drop := fs.Int("drop", 0, "drop every Nth video packet (0 disables)")
	reorder := fs.Int("reorder", 0, "reorder arrival in runs of N (0 disables)")
	duplicate := fs.Int("duplicate", 0, "duplicate every Nth packet (0 disables)")
	truncate := fs.Int("truncate-tail", 0, "drop the last N records and truncate one")
	if err := fs.Parse(args); err != nil {
		return model.ExitInternal
	}
	if *out == "" {
		fmt.Fprintln(os.Stderr, "synth: --out is required")
		return model.ExitInternal
	}
	opts := fixture.Options{
		Case:           fixture.Case(*caseName),
		DurationMS:     int(dur.d / time.Millisecond),
		DropEvery:      *drop,
		ReorderRun:     *reorder,
		DuplicateEvery: *duplicate,
		TruncateTail:   *truncate,
	}
	switch opts.Case {
	case fixture.CaseNormal, fixture.CaseResume:
		// Clean stream; any damage flags still apply if given.
	case fixture.CaseDamaged:
		if opts.DropEvery == 0 {
			opts.DropEvery = 17
		}
		if opts.ReorderRun == 0 {
			opts.ReorderRun = 9
		}
		if opts.DuplicateEvery == 0 {
			opts.DuplicateEvery = 5
		}
		if opts.TruncateTail == 0 {
			opts.TruncateTail = 13
		}
	default:
		fmt.Fprintf(os.Stderr, "synth: unknown case %q\n", *caseName)
		return model.ExitInternal
	}
	astiav.SetLogLevel(astiav.LogLevelError)
	syn, err := fixture.Generate(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "synth: %v\n", err)
		return model.ExitInternal
	}
	stats, err := fixture.WriteRTPF(*out, syn.Packets, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "synth: %v\n", err)
		return model.ExitInternal
	}
	size := int64(0)
	if st, err := os.Stat(*out); err == nil {
		size = st.Size()
	}
	fmt.Printf("case=%s out=%s duration_ms=%d bytes=%d records=%d dropped=%d reordered=%d duplicate=%d truncated=%t\n",
		opts.Case, *out, opts.DurationMS, size, stats.Records, stats.Dropped, stats.Reordered, stats.Duplicated, stats.Truncated)
	return model.ExitOK
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	input := fs.String("input", "", "input RTPF file")
	out := fs.String("out", "", "output directory")
	bitrate := fs.Int("target-bitrate", 1_200_000, "target video bitrate in bits per second")
	queue := fs.Int("queue", 8, "bounded stage queue capacity (1..64)")
	reorder := fs.Int("reorder-window", 16, "RTP reorder window (1..64)")
	stopAfter := fs.Int("stop-after-segment", 0, "pause after K committed segments")
	resume := fs.Bool("resume", false, "resume from the checkpoint in --out")
	var segMax durationFlag
	segMax.d = 6 * time.Second
	fs.Var(&segMax, "segment-max", "maximum segment duration (2s..10s)")
	var segMin durationFlag
	segMin.d = 2 * time.Second
	fs.Var(&segMin, "segment-min", "minimum segment duration (2s..10s)")
	threshold := fs.Float64("silence-threshold-dbfs", -45, "silence RMS threshold in dBFS")
	silMin := fs.Int("silence-min-ms", 500, "minimum silence duration in milliseconds")
	if err := fs.Parse(args); err != nil {
		return model.ExitInternal
	}
	if *input == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "run: --input and --out are required")
		return model.ExitInternal
	}
	cfg := pipeline.DefaultConfig()
	cfg.InputPath = *input
	cfg.OutDir = *out
	cfg.TargetBitrate = *bitrate
	cfg.Queue = *queue
	cfg.ReorderWindow = *reorder
	cfg.StopAfter = *stopAfter
	cfg.Resume = *resume
	cfg.SegmentMax = segMax.d
	cfg.SegmentMin = segMin.d
	cfg.SilenceDBFS = *threshold
	cfg.SilenceMinMS = *silMin

	astiav.SetLogLevel(astiav.LogLevelError)
	res, err := pipeline.Run(context.Background(), cfg)
	printRunResult(res, err)
	if err != nil {
		code := model.ExitCode(err)
		if code == model.ExitInternal {
			fmt.Fprintf(os.Stderr, "run: %v\n", err)
		}
		return code
	}
	return model.ExitOK
}

func printRunResult(res *pipeline.RunResult, err error) {
	if res == nil {
		if err != nil {
			fmt.Fprintf(os.Stderr, "run: %v\n", err)
		}
		return
	}
	q := res.Quality
	c := res.Counters
	fmt.Printf("dropped=%d reordered=%d duplicate=%d truncated=%d corrupt=%d late=%d\n",
		c.Dropped, c.Reordered, c.Duplicate, c.Truncated, c.Corrupt, c.Late)
	fmt.Printf("bitrate_target=%d bitrate_actual=%d bitrate_deviation_pct=%.2f\n", q.BitrateTarget, q.BitrateActual, q.BitrateDeviationPct)
	fmt.Printf("segments=%d silence_ms=%d duplicate_count=%d manifest_alignment_error_ms=%d\n", q.Segments, q.SilenceMS, q.DuplicateCount, q.AlignmentErrorMS)
	fmt.Printf("unknown_audio_ms=%d video_frames=%d audio_frames=%d\n", q.UnknownAudioMS, q.VideoFrames, q.AudioFrames)
	fmt.Printf("peak_memory_mb=%d committed=%v\n", res.PeakMemoryMB, res.CommittedIDs)
	if res.ManifestPath != "" {
		fmt.Printf("manifest=%s manifest_sha256=%s\n", res.ManifestPath, res.ManifestSHA256)
	}
	if err != nil {
		if errors.Is(err, model.ErrPaused) {
			fmt.Println("status=paused")
		} else if model.IsUnrecoverable(err) {
			fmt.Printf("status=unrecoverable error=%q\n", err.Error())
		} else {
			fmt.Printf("status=error error=%q\n", err.Error())
		}
		return
	}
	fmt.Println("status=complete")
}

func cmdVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	path := fs.String("manifest", "", "manifest.json to verify")
	segmentsDir := fs.String("segments-dir", "", "override directory containing segment files")
	if err := fs.Parse(args); err != nil {
		return model.ExitInternal
	}
	if *path == "" {
		fmt.Fprintln(os.Stderr, "verify: --manifest is required")
		return model.ExitInternal
	}
	report, err := verifyManifest(*path, *segmentsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify: %v\n", err)
		return model.ExitUnrecoverable
	}
	fmt.Print(report.text())
	if !report.ok {
		return model.ExitUnrecoverable
	}
	return model.ExitOK
}

// verifyReport is the outcome of checking a manifest.
type verifyReport struct {
	ok      bool
	summary string
	lines   []string
}

func (v verifyReport) text() string {
	var b strings.Builder
	for _, l := range v.lines {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	b.WriteString(v.summary)
	b.WriteByte('\n')
	return b.String()
}

// verifyManifest checks segment files against their recorded checksums.
func verifyManifest(path, segmentsDir string) (verifyReport, error) {
	rep := verifyReport{}
	b, err := os.ReadFile(path)
	if err != nil {
		return rep, err
	}
	var m manifest.Manifest
	if err := jsonUnmarshal(b, &m); err != nil {
		return rep, fmt.Errorf("decode manifest: %w", err)
	}
	dir := segmentsDir
	if dir == "" {
		dir = filepath.Dir(path)
	}
	var missing, mismatch int
	var totalBytes int64
	for _, s := range m.Segments {
		if s.Deduped {
			continue
		}
		p := filepath.Join(dir, s.Name)
		sum, n, err := manifest.HashFile(p)
		if err != nil {
			missing++
			rep.lines = append(rep.lines, fmt.Sprintf("segment=%s status=missing", s.Name))
			continue
		}
		if sum != s.SHA256 {
			mismatch++
			rep.lines = append(rep.lines, fmt.Sprintf("segment=%s status=mismatch expected=%s actual=%s", s.Name, s.SHA256, sum))
			continue
		}
		totalBytes += n
		rep.lines = append(rep.lines, fmt.Sprintf("segment=%s status=ok bytes=%d sha256=%s", s.Name, n, sum))
	}
	rep.ok = missing == 0 && mismatch == 0
	rep.summary = fmt.Sprintf("verify segments=%d bytes=%d missing=%d mismatch=%d manifest_sha256=%s manifest_alignment_error_ms=%d bitrate_deviation_pct=%.2f silence_ms=%d duplicate_count=%d",
		len(m.Segments), totalBytes, missing, mismatch, hashBytes(b), m.Quality.AlignmentErrorMS, m.Quality.BitrateDeviationPct, m.Quality.SilenceMS, m.Quality.DuplicateCount)
	return rep, nil
}

func hashBytes(b []byte) string {
	return sha256Hex(b)
}
