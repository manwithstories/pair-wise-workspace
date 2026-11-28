// Command mediasync is the terminal adapter for the media metadata
// pipeline. It exposes two subcommands:
//
//	mediasync fixture  - deterministically generate sample source material
//	mediasync process  - parse, align and publish HLS manifests
//
// All behavior is driven by flags; there is no graphical dependency.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"mediasync/internal/fixture"
	"mediasync/internal/model"
)

func main() {
	code := run(os.Args[1:])
	os.Exit(code)
}

func run(args []string) int {
	if len(args) == 0 {
		printUsage()
		return 2
	}
	switch args[0] {
	case "fixture":
		return runFixture(args[1:])
	case "process":
		return runProcess(args[1:])
	case "-h", "--help", "help":
		printUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "error=unknown_command value=%q\n", args[0])
		return 2
	}
}

func printUsage() {
	fmt.Fprint(os.Stderr, `mediasync - deterministic media metadata pipeline

Usage:
  mediasync fixture --seed N --renditions N --segments N --events N --out DIR
                    [--case name] [--fault-offset N]
  mediasync process --input DIR --out DIR --checkpoint FILE [--resume]
                    [--interrupt-after stage] [--cache-dir DIR]
                    [--segments N] [--renditions N]

Exit codes: 0 ok, 2 argument error, 3 corrupt input,
            4 provenance/hash failure, 75 saved checkpoint and interrupted.
`)
}

// kv prints a stable key=value terminal line.
func kv(key string, value any) {
	fmt.Printf("%s=%v\n", key, value)
}

func fail(err error) int {
	if me, ok := model.AsError(err); ok {
		kv("error_code", me.Code)
		kv("material", orDash(me.Material))
		kv("track", orDash(me.Track))
		if me.ExpectedByte >= 0 {
			kv("expected_byte", me.ExpectedByte)
		}
		if me.BadByte >= 0 {
			kv("bad_byte", me.BadByte)
		}
		fmt.Fprintf(os.Stderr, "error=%s\n", me.Error())
		return me.ExitCode()
	}
	fmt.Fprintf(os.Stderr, "error=%v\n", err)
	return 1
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func runFixture(args []string) int {
	fs := newFlagSet("fixture")
	seed := fs.Int64("seed", 1)
	renditions := fs.Int("renditions", 3)
	segments := fs.Int("segments", 60)
	events := fs.Int("events", 10000)
	out := fs.String("out", "")
	faultCase := fs.String("case", "")
	faultOffset := fs.Int("fault-offset", 0)
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(os.Stderr, "error=%s\n", err)
		return 2
	}
	if *out == "" {
		fmt.Fprintln(os.Stderr, "error=ARGUMENT_INVALID: --out is required")
		return 2
	}
	spec := fixture.Spec{
		Seed: *seed, Renditions: *renditions, Segments: *segments,
		Events: *events, Case: *faultCase, FaultOffset: *faultOffset,
	}
	if err := writeFixtureTree(*out, spec); err != nil {
		return fail(err)
	}
	kv("status", "fixture_written")
	kv("seed", *seed)
	kv("renditions", *renditions)
	kv("segments", *segments)
	kv("events", *events)
	kv("out", *out)
	if *faultCase != "" {
		kv("case", *faultCase)
		kv("fault_offset", *faultOffset)
	}
	return 0
}

func writeFixtureTree(dir string, spec fixture.Spec) error {
	for r := 0; r < spec.Renditions; r++ {
		files, err := fixture.Build(spec, r)
		if err != nil {
			return err
		}
		for _, f := range files {
			if err := fixture.SafeName(f.Name); err != nil {
				return model.NewError(model.ErrCodePathEscape, f.Name, "", err.Error())
			}
			path := filepath.Join(dir, f.Name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, f.Data, 0o644); err != nil {
				return err
			}
		}
	}
	// Sidecar manifest records the generation parameters for provenance.
	meta := fmt.Sprintf("seed=%d\nrenditions=%d\nsegments=%d\nevents=%d\ncase=%s\nfault_offset=%d\n",
		spec.Seed, spec.Renditions, spec.Segments, spec.Events, spec.Case, spec.FaultOffset)
	if err := os.WriteFile(filepath.Join(dir, fixture.ManifestName()),
		[]byte(meta), 0o644); err != nil {
		return err
	}
	return nil
}
