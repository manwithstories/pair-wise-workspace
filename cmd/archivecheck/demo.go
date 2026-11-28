package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"

	"archivecheck/internal/adapter"
	"archivecheck/internal/adapter/sequence"
	"archivecheck/internal/timeline"
)

func runDemo(args []string, stdout io.Writer) error {
	fs := newFlagSet("demo")
	seed := fs.Int64("seed", 17, "deterministic seed")
	tracks := fs.Int("tracks", 4, "number of tracks")
	frames := fs.Int("frames", 2400, "source frames per track")
	queue := fs.Int("queue", 2, "bounded queue capacity")
	slow := fs.Duration("slow-consumer", 0, "artificial per-frame consumer delay")
	faultSet := fs.String("fault-set", "all", "fault injection: all or none")
	out := fs.String("out", "", "bundle output directory")
	sampleRate := fs.Int64("sample-rate", defaultSampleRate, "composition samples per second")
	segmentSize := fs.Int("segment-frames", defaultSegmentSize, "frames per segment")
	budget := fs.Int64("budget", defaultBudget, "in-flight byte budget")
	if err := fs.Parse(args); err != nil {
		return usagef("%v", err)
	}
	if fs.NArg() != 0 {
		return usagef("unexpected argument %q", fs.Arg(0))
	}
	cfg, err := validateDemo(demoConfig{
		Seed: *seed, Tracks: *tracks, Frames: *frames, Queue: *queue,
		SlowCon: *slow, FaultSet: *faultSet, Out: *out, SampleRate: *sampleRate,
		SegmentSize: *segmentSize, BudgetBytes: *budget,
	})
	if err != nil {
		return err
	}
	return executeDemo(context.Background(), cfg, stdout)
}

// layerPlan is the CLI-side declaration of one track's stack position.
type layerPlan struct {
	Name    string
	Layer   int
	Opacity float64
}

func (l layerPlan) spec() timeline.LayerSpec {
	return timeline.LayerSpec{Name: l.Name, Layer: l.Layer, Opacity: l.Opacity}
}

func (p layerPlan) String() string {
	return fmt.Sprintf("%s(layer=%d,opacity=%.2f)", p.Name, p.Layer, p.Opacity)
}

// acceptanceError marks a run whose measured metrics fall short of the
// documented acceptance thresholds. It maps to exit code 1.
type acceptanceError struct{ reasons []string }

func (a *acceptanceError) Error() string {
	return "acceptance failed: " + strings.Join(a.reasons, "; ")
}

func executeDemo(ctx context.Context, cfg demoConfig, out io.Writer) error {
	fmt.Fprintf(out, "demo seed=%d tracks=%d frames=%d queue=%d slow=%v fault-set=%s out=%s\n",
		cfg.Seed, cfg.Tracks, cfg.Frames, cfg.Queue, cfg.SlowCon, cfg.FaultSet, cfg.Out)

	sd := newSeeder(cfg, cfg.Out)
	manifestPaths, planted, err := sd.writeAll()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "source: %d tracks x %d frames, %d corrupted frames planted\n",
		cfg.Tracks, cfg.Frames, planted)

	reg := adapter.NewRegistry()
	if err := sequence.Register(reg); err != nil {
		return err
	}
	manifests, err := openManifests(cfg.Out, manifestPaths, reg)
	if err != nil {
		return err
	}
	layers := sd.trackLayers()
	specs := make([]timeline.LayerSpec, len(layers))
	for i, l := range layers {
		specs[i] = l.spec()
		fmt.Fprintf(out, "track %s %s\n", l.Name, l)
	}
	plan, err := timeline.Build(specs, manifests, cfg.SampleRate)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s\n", plan)
	report := &demoReport{cfg: cfg, out: out, plan: plan, faultCases: map[string]bool{}}
	if err := report.writeInitial(ctx, sd); err != nil {
		return err
	}
	report.print()
	if err := report.writePaused(ctx, sd); err != nil {
		return err
	}
	if errs := report.acceptance(); len(errs) > 0 {
		return &acceptanceError{reasons: errs}
	}
	fmt.Fprintf(out, "bundle=%s\n", cfg.Out)
	fmt.Fprintln(out, "hint: run `archivecheck verify --bundle "+cfg.Out+"` to re-check segment digests independently")
	return nil
}

func openManifests(root string, paths []string, reg *adapter.Registry) ([]adapter.Manifest, error) {
	out := make([]adapter.Manifest, 0, len(paths))
	for _, p := range paths {
		m, err := sequence.OpenManifest(root, p, reg)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

var errAcceptance = errors.New("acceptance")

// sortedKeys is a small helper for deterministic diagnostic ordering.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var _ = errors.Is
var _ = flag.ErrHelp
