// Command archivecheck restores layered historical edits into a verified,
// restartable archive bundle. It is a pure terminal tool with no GUI or
// network dependencies.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"archivecheck/internal/media"
)

// Process exit codes, part of the acceptance contract.
const (
	exitPass     = 0
	exitMismatch = 1
	exitInvalid  = 2
	exitIO       = 3
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func usage(w io.Writer) {
	fmt.Fprintln(w, `archivecheck — layered frame archive restorer

usage:
  archivecheck demo   --seed N --tracks N --frames N --queue N \
                      --slow-consumer DUR --fault-set all --out DIR
  archivecheck verify --bundle DIR

exit codes: 0 pass, 1 acceptance mismatch, 2 invalid arguments/manifest,
            3 unrecoverable I/O error`)
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitInvalid
	}
	var err error
	switch args[0] {
	case "demo":
		err = runDemo(args[1:], stdout)
	case "verify":
		err = runVerify(args[1:], stdout)
	case "help", "-h", "--help":
		usage(stdout)
		return exitPass
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		usage(stderr)
		return exitInvalid
	}
	if err == nil {
		return exitPass
	}
	fmt.Fprintf(stderr, "archivecheck: %v\n", err)
	return exitCode(err)
}

// exitCode maps an error onto the documented exit codes.
func exitCode(err error) int {
	var acc *acceptanceError
	if errors.As(err, &acc) {
		return exitMismatch
	}
	if f, ok := media.AsFault(err); ok {
		switch f.Code {
		case media.FaultUnrecoverableIO:
			return exitIO
		case media.FaultInvalidManifest, media.FaultUnknownVersion,
			media.FaultDuplicateSequence, media.FaultDuplicateTimestamp,
			media.FaultUnsafePath, media.FaultTimebaseInvalid,
			media.FaultIndexCorrupt, media.FaultIndexDuplicate,
			media.FaultIndexOutOfRange, media.FaultFrameTooLarge,
			media.FaultDimensionMismatch, media.FaultBudgetExceeded:
			return exitInvalid
		default:
			return exitMismatch
		}
	}
	var ue *usageError
	if errors.As(err, &ue) {
		return exitInvalid
	}
	return exitIO
}

// usageError is returned for malformed command lines.
type usageError struct{ msg string }

func (u *usageError) Error() string { return "invalid arguments: " + u.msg }

func usagef(format string, args ...any) error {
	return &usageError{msg: fmt.Sprintf(format, args...)}
}

// newFlagSet builds a flag set that reports errors through our usage type.
func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}
