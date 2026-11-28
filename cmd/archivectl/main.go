// Command archivectl restores multi-track PCM/WAV preservation sets.
//
// It is a terminal-only tool: every operation is driven by flags and reported
// on stdout.  Subcommands:
//
//	archivectl fixtures --out DIR
//	archivectl restore  --input DIR_OR_MANIFEST --out DIR --profile PROFILE
//	                    [--policy manifest|primary] [--stop-after prepared]
//	archivectl resume   --out DIR
//	archivectl verify   --out DIR
//
// Exit codes: 0 success, 2 malformed input, 3 unresolved conflict, 4
// verification mismatch, 75 simulated interruption.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/clearliu/archivectl/internal/fault"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "fixtures":
		err = cmdFixtures(rest, stdout)
	case "restore":
		err = cmdRestore(rest, stdout)
	case "resume":
		err = cmdResume(rest, stdout)
	case "verify":
		err = cmdVerify(rest, stdout)
	case "-h", "--help", "help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "archivectl: unknown subcommand %q\n\n", cmd)
		usage(stderr)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "archivectl: %v\n", err)
		return fault.ExitCode(err)
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprint(w, `archivectl - local PCM/WAV preservation-set restoration

usage:
  archivectl fixtures --out DIR
  archivectl restore  --input DIR_OR_MANIFEST --out DIR --profile PROFILE
                      [--policy manifest|primary] [--chunk-size FRAMES]
                      [--stop-after prepared]
  archivectl resume   --out DIR
  archivectl verify   --out DIR

profiles:
  pcm48-24-4  48000 Hz, 24-bit, 4 channels (quad)
  pcm48-16-2  48000 Hz, 16-bit, 2 channels (stereo)

exit codes: 0 ok, 2 malformed, 3 unresolved conflict, 4 verify mismatch,
            75 simulated interruption
`)
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// parseFlags rejects stray positional arguments so a mistyped invocation is a
// usage error rather than a silently ignored one.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return fault.Formatf(name(fs), "%v", err)
	}
	if fs.NArg() > 0 {
		return fault.Formatf(name(fs), "unexpected argument %q", fs.Arg(0))
	}
	return nil
}

func name(fs *flag.FlagSet) string { return fs.Name() }

// cleanOut normalises an output path so terminal hints never show a doubled
// separator when TMPDIR already ends in a slash.
func cleanOut(p string) string { return filepath.Clean(p) }
