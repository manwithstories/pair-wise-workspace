package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"mediasync/internal/manifest"
	"mediasync/internal/model"
	"mediasync/internal/pipeline"
)

// flagSet wraps the standard library flag package so flag parsing errors map
// to exit code 2 instead of the default ExitOnError behavior.
type flagSet struct {
	*flag.FlagSet
}

func newFlagSet(name string) *flagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return &flagSet{fs}
}

func (f *flagSet) String(name, def string) *string {
	return f.FlagSet.String(name, def, "")
}

func (f *flagSet) Int(name string, def int) *int {
	return f.FlagSet.Int(name, def, "")
}

func (f *flagSet) Int64(name string, def int64) *int64 {
	return f.FlagSet.Int64(name, def, "")
}

func (f *flagSet) Bool(name string, def bool) *bool {
	return f.FlagSet.Bool(name, def, "")
}

func defaultBandwidths(n int) []manifest.RenditionConfig {
	bw := []uint32{400000, 1200000, 2400000, 4000000, 8000000}
	res := []string{"640x360", "1280x720", "1280x720", "1920x1080", "1920x1080"}
	codecs := []string{"avc1.64001f", "avc1.640028", "avc1.640029", "avc1.640032", "avc1.640033"}
	out := make([]manifest.RenditionConfig, 0, n)
	for i := 0; i < n; i++ {
		idx := i
		if idx >= len(bw) {
			idx = len(bw) - 1
		}
		out = append(out, manifest.RenditionConfig{
			Name:       fmt.Sprintf("v%d", i),
			Bandwidth:  bw[idx],
			Codecs:     codecs[idx],
			Resolution: res[idx],
		})
	}
	return out
}

func runProcess(args []string) int {
	fs := newFlagSet("process")
	input := fs.String("input", "")
	out := fs.String("out", "")
	checkpointPath := fs.String("checkpoint", "")
	cacheDir := fs.String("cache-dir", "")
	resume := fs.Bool("resume", false)
	interruptAfter := fs.String("interrupt-after", "")
	segments := fs.Int("segments", 60)
	renditionCount := fs.Int("renditions", 3)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *input == "" || *out == "" || *checkpointPath == "" {
		fmt.Fprintln(os.Stderr, "error=ARGUMENT_INVALID: --input, --out and --checkpoint are required")
		return 2
	}
	cache := *cacheDir
	if cache == "" {
		cache = filepath.Join(filepath.Dir(*checkpointPath), ".mediasync-cache")
	}
	opts := pipeline.Options{
		InputDir:       *input,
		OutputDir:      *out,
		CheckpointPath: *checkpointPath,
		CacheDir:       cache,
		Resume:         *resume,
		InterruptAfter: *interruptAfter,
		Renditions:     defaultBandwidths(*renditionCount),
		SegmentCount:   *segments,
	}
	runner, err := pipeline.New(opts)
	if err != nil {
		return fail(err)
	}
	m, err := runner.Run()
	if err != nil {
		if me, ok := model.AsError(err); ok && me.Code == model.ErrCodeInterrupted {
			// Interrupt is an expected, checkpoint-backed outcome (75).
			kv("status", "interrupted")
			kv("interrupt_after", *interruptAfter)
			kv("checkpoint", *checkpointPath)
			return 75
		}
		return fail(err)
	}
	kv("status", "ok")
	kv("events", m.Events)
	kv("aligned_max_skew_ticks", m.AlignedMaxSkew)
	kv("source_hash_verified", m.SourceHashVerified)
	kv("cache_hit", m.CacheHits)
	kv("cache_miss", m.CacheMisses)
	kv("resume_ms", m.ResumeMS)
	kv("manifest_sha256", m.ManifestSHA256)
	return 0
}
