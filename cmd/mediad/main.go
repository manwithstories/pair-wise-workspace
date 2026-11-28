// Command mediad demonstrates the local MXF/MP4 gathering pipeline:
// deterministic fixture generation, metadata normalization, segmentation,
// silence/fingerprint analysis, bounded streaming, cache validation and
// resumable checkpoints — with no network or GUI dependencies.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/asticode/go-astiav"
	"github.com/mx-gather/mediad/internal/media"
)

const (
	exitOK             = 0
	exitArgument       = 2
	exitUnrecoverable  = 3
	exitInterrupted    = 4
	queueCap     int64 = 256 * 1024 * 1024
)

func init() {
	// Keep terminal output focused on pipeline metrics; encoder statistics
	// are libav C-level noise irrelevant to the demo assertions.
	astiav.SetLogLevel(astiav.LogLevelQuiet)
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] != "demo" {
		fmt.Fprintln(os.Stderr, "usage: mediad demo --work <dir> [flags]")
		return exitArgument
	}
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	work := fs.String("work", "", "working directory for fixtures, cache, checkpoint and output")
	seed := fs.Int64("seed", 17, "deterministic fixture seed")
	slow := fs.Duration("slow-consumer", 0, "artificial per-item consumer delay (backpressure demo)")
	interrupt := fs.Int("interrupt-after", 0, "commit N segments then interrupt; 0 disables")
	resume := fs.Bool("resume", false, "resume from an existing checkpoint after interruption")
	if err := fs.Parse(args[1:]); err != nil {
		return exitArgument
	}
	if *work == "" {
		fmt.Fprintln(os.Stderr, "--work is required")
		return exitArgument
	}

	inputs, err := buildDemoInputs(*work, *seed)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fixture generation failed: %v\n", err)
		return exitUnrecoverable
	}

	cfg := media.PipelineConfig{
		WorkDir:        *work,
		QueueLimit:     queueCap,
		Segment:        media.SegmentConfig{CutIntervalUs: 300_000},
		Silence:        media.DefaultSilenceConfig(),
		SlowConsumer:   *slow,
		InterruptAfter: *interrupt,
	}

	p, err := media.NewPipeline(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pipeline init: %v\n", err)
		return exitUnrecoverable
	}
	manifest, m, err := p.Run(context.Background(), inputs)
	if err != nil && err != media.ErrInterrupt {
		fmt.Fprintf(os.Stderr, "pipeline failed: %v\n", err)
		return classifyError(err)
	}

	// On a deliberate interrupt, optionally resume in a fresh pipeline run
	// against the same work directory and complete the remaining work.
	if err == media.ErrInterrupt && *resume {
		fmt.Println("interrupted; resuming from checkpoint ...")
		p2, rerr := media.NewPipeline(media.PipelineConfig{
			WorkDir:      *work,
			QueueLimit:   queueCap,
			Segment:      cfg.Segment,
			Silence:      cfg.Silence,
			SlowConsumer: *slow,
		})
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "resume init: %v\n", rerr)
			return exitUnrecoverable
		}
		manifest, m, rerr = p2.Run(context.Background(), inputs)
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "resume failed: %v\n", rerr)
			return classifyError(rerr)
		}
	} else if err == media.ErrInterrupt {
		printMetrics(m, "")
		return exitInterrupted
	}

	printMetrics(m, m.OutputSHA)
	if failed := assertDemo(manifest, m); failed != "" {
		fmt.Fprintf(os.Stderr, "ASSERTION FAILED: %s\n", failed)
		return exitUnrecoverable
	}
	return exitOK
}

// buildDemoInputs materializes normal, corrupt and boundary fixtures.
func buildDemoInputs(work string, seed int64) ([]media.SourceInput, error) {
	if err := os.MkdirAll(work, 0o755); err != nil {
		return nil, err
	}
	normal, err := media.GenerateFixture(media.FixtureSpec{
		Name: "studio-interview.mp4", Format: "mp4", Width: 96, Height: 72,
		FPS: 25, Frames: 40, Seed: seed,
		ContainerRotation: 90,
		Color:             &media.ColorDesc{Primaries: "bt709", Transfer: "bt709", Space: "bt709", Range: "mpeg"},
	})
	if err != nil {
		return nil, err
	}
	// A second healthy source carrying an explicit track-level declaration
	// that conflicts with the container, exercising adjudication.
	declared, err := media.GenerateFixture(media.FixtureSpec{
		Name: "field-b-roll.mp4", Format: "mp4", Width: 64, Height: 48,
		FPS: 25, Frames: 30, Seed: seed + 1,
		Color: &media.ColorDesc{Primaries: "bt709", Transfer: "bt709", Space: "bt709", Range: "mpeg"},
	})
	if err != nil {
		return nil, err
	}
	// Boundary: a minimal single-frame source.
	boundary, err := media.GenerateFixture(media.FixtureSpec{
		Name: "remote-vo.mp4", Format: "mp4", Width: 32, Height: 24,
		FPS: 25, Frames: 1, Seed: seed + 2,
	})
	if err != nil {
		return nil, err
	}
	// MXF container source (MPEG-2 essence), exercising the second
	// supported container with its own strict-standard handling.
	tape, err := media.GenerateFixture(media.FixtureSpec{
		Name: "archive-tape.mxf", Format: "mxf", Width: 64, Height: 48,
		FPS: 25, Frames: 24, Seed: seed + 4,
		Color: &media.ColorDesc{Primaries: "bt709", Transfer: "bt709", Space: "bt709", Range: "mpeg"},
	})
	if err != nil {
		return nil, err
	}
	// Corrupt: a truncated box whose first missing byte is detectable.
	full, err := media.GenerateFixture(media.FixtureSpec{
		Name: "damaged-capture.mp4", Format: "mp4", Width: 48, Height: 32,
		FPS: 25, Frames: 20, Seed: seed + 3,
	})
	if err != nil {
		return nil, err
	}
	corrupt := full[:len(full)*2/3]

	inputs := []media.SourceInput{
		{Path: "studio-interview.mp4", Data: normal,
			Declared: media.TrackDeclSet{0: {HasRotation: true, Rotation: 180}}},
		// Byte-identical content with identical presentation declaration,
		// arriving under a different path: the pipeline flags its segments
		// as duplicates of the first copy. The matching rotation declaration
		// is essential — a different transform means genuinely different
		// normalized content and must NOT dedup.
		{Path: "studio-interview-backup.mp4", Data: normal,
			Declared: media.TrackDeclSet{0: {HasRotation: true, Rotation: 180}}},
		{Path: "field-b-roll.mp4", Data: declared,
			Declared: media.TrackDeclSet{0: {HasCrop: true, Crop: media.Crop{X: 4, Y: 4, Width: 40, Height: 32}}}},
		{Path: "remote-vo.mp4", Data: boundary},
		{Path: "archive-tape.mxf", Data: tape},
		{Path: "damaged-capture.mp4", Data: corrupt, Corrupt: true},
	}
	return inputs, nil
}

func printMetrics(m *media.Metrics, sha string) {
	fmt.Printf("bad_offset_delta=%dB (limit 1B)\n", m.BadOffsetDelta)
	fmt.Printf("resume_ms=%d (limit 1500)\n", m.ResumeMs)
	fmt.Printf("peak_queue_bytes=%d (limit %d)\n", m.PeakQueueBytes, queueCap)
	fmt.Printf("source_verified=%t\n", m.SourceVerified)
	if sha != "" {
		fmt.Printf("output_sha256=%s\n", sha)
	}
	fmt.Printf("committed=%d skipped_corrupt=%d\n", m.Committed, m.SkippedCorrupt)
}

// assertDemo enforces every acceptance criterion and returns a non-empty
// failure description when one is violated.
func assertDemo(manifest *media.Manifest, m *media.Metrics) string {
	if m.BadOffsetDelta > 1 {
		return fmt.Sprintf("bad offset delta %d > 1B", m.BadOffsetDelta)
	}
	if m.ResumeMs > 1500 {
		return fmt.Sprintf("resume_ms %d > 1500", m.ResumeMs)
	}
	if m.PeakQueueBytes > queueCap {
		return fmt.Sprintf("peak queue %d > cap", m.PeakQueueBytes)
	}
	if !m.SourceVerified {
		return "source not verified"
	}
	if len(m.OutputSHA) != 64 {
		return "output sha256 is not 64 hex chars"
	}
	if manifest == nil || len(manifest.Segments) == 0 {
		return "no segments committed"
	}
	if m.SkippedCorrupt < 1 {
		return "corrupt fixture was not skipped"
	}
	return ""
}

func classifyError(err error) int {
	if se, ok := media.AsError(err); ok {
		switch se.Kind {
		case media.KindSourceMismatch, media.KindUnrecoverable, media.KindCorrupt:
			return exitUnrecoverable
		case media.KindArgument:
			return exitArgument
		case media.KindCanceled:
			return exitInterrupted
		}
	}
	return exitUnrecoverable
}
