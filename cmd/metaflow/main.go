// Command metaflow is the terminal front end for the metadata timing kernel.
//
// Commands:
//
//	metaflow fixture --seed N --out DIR [--damage MODE --at OFF]
//	metaflow run --manifest FILE --work DIR [--queue N] [--max-memory-mib N]
//	              [--interrupt-after-page N] [--resume]
//	metaflow verify --left DIR --right DIR
//	metaflow query --work DIR --at NS | --from NS --to NS
package main

import (
	"errors"
	"fmt"
	"os"
)

// Exit codes are part of the acceptance contract.
const (
	exitOK          = 0
	exitUsage       = 2
	exitInvalid     = 2
	exitRejected    = 2
	exitResumeDeny  = 3
	exitInterrupted = 75
)

func main() {
	os.Exit(dispatch(os.Args[1:]))
}

func dispatch(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return exitUsage
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "fixture":
		return cmdFixture(rest)
	case "run":
		return cmdRun(rest)
	case "verify":
		return cmdVerify(rest)
	case "query":
		return cmdQuery(rest)
	case "help", "-h", "--help":
		usage(os.Stdout)
		return exitOK
	default:
		fmt.Fprintf(os.Stderr, "metaflow: unknown command %q\n", cmd)
		usage(os.Stderr)
		return exitUsage
	}
}

func usage(w *os.File) {
	fmt.Fprint(w, `metaflow - metadata timing and index kernel

usage:
  metaflow fixture --seed N --out DIR [--damage MODE --at OFF]
  metaflow run --manifest FILE --work DIR [--queue N] [--max-memory-mib N]
                [--interrupt-after-page N] [--resume]
  metaflow verify --left DIR --right DIR
  metaflow query --work DIR --at NS | --from NS --to NS

exit codes: 0 success, 2 invalid manifest/input or rejected publish,
3 checkpoint digest mismatch, 75 interrupted
`)
}

// fail renders a MediaError-shaped failure and returns the chosen exit code.
func fail(err error, code int) int {
	var me interface{ Error() string }
	if errors.As(err, &me) {
		fmt.Fprintf(os.Stderr, "metaflow: %s\n", err.Error())
	} else {
		fmt.Fprintf(os.Stderr, "metaflow: %v\n", err)
	}
	return code
}
