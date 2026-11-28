package main

import (
	"fmt"
	"io"

	"github.com/clearliu/archivectl/internal/fault"
	"github.com/clearliu/archivectl/internal/metadata"
)

func cmdRestore(args []string, stdout io.Writer) error {
	fs := newFlagSet("restore", io.Discard)
	input := fs.String("input", "", "fixture directory or manifest.json to restore")
	out := fs.String("out", "", "delivery directory to publish")
	profileName := fs.String("profile", "pcm48-24-4", "delivery profile")
	policy := fs.String("policy", "manifest", "conflict policy: manifest or primary")
	chunk := fs.Int64("chunk-size", 0, "source frame block size (0 = from manifest)")
	stopAfter := fs.String("stop-after", "", "stop after a stage to simulate interruption (prepared)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *input == "" {
		return fault.Formatf("restore", "--input is required")
	}
	if *out == "" {
		return fault.Formatf("restore", "--out is required")
	}
	prof, err := lookupProfile(*profileName)
	if err != nil {
		return err
	}
	pol := metadata.Policy(*policy)
	if !pol.Valid() {
		return fault.Formatf("restore", "--policy %q must be manifest or primary", *policy)
	}
	if *chunk < 0 {
		return fault.Formatf("restore", "--chunk-size must be non-negative")
	}
	fmt.Fprintf(stdout, "restore: input=%s out=%s profile=%s\n", *input, *out, prof.Name)
	return runRestore(restoreOptions{
		Input: *input, Out: *out, Profile: prof, Policy: pol,
		ChunkSize: *chunk, StopAfter: *stopAfter, Stdout: stdout,
	})
}
