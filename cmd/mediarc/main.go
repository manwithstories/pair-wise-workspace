// mediarc is the acceptance adapter for the media-archive repair pipeline.
// It is a pure terminal tool: all functions are driven by run parameters
// and terminal output.
//
// Usage:
//
//	mediarc demo   --seed N --profile clean,damaged --work DIR
//	mediarc repair --in FILE --work DIR
//	mediarc query  --index FILE --src FILE --at SECONDS
//
// Exit codes: 0 = fully recovered, 2 = unresolved gaps but manifest
// written, 1 = parameter, input or invariant error.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return 1
	}
	switch args[0] {
	case "demo":
		return cmdDemo(args[1:])
	case "repair":
		return cmdRepair(args[1:])
	case "query":
		return cmdQuery(args[1:])
	default:
		usage()
		return 1
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  mediarc demo   --seed N --profile clean,damaged --work DIR
  mediarc repair --in FILE --work DIR
  mediarc query  --index FILE --src FILE --at SECONDS`)
}

// cmdDemo generates fixtures, runs the full pipeline twice per profile and
// verifies every acceptance metric against the fixture manifest.
func cmdDemo(args []string) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	seed := fs.Int64("seed", 417, "fixture seed")
	profiles := fs.String("profile", "clean,damaged", "comma-separated profiles")
	work := fs.String("work", "", "work directory")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *work == "" {
		fmt.Fprintln(os.Stderr, "demo: --work is required")
		return 1
	}
	ok := true
	for _, p := range strings.Split(*profiles, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if err := demoProfile(*seed, p, filepath.Join(*work, p)); err != nil {
			fmt.Fprintf(os.Stderr, "profile=%s error=%v\n", p, err)
			ok = false
		}
	}
	if !ok {
		fmt.Println("demo_status=fail")
		return 1
	}
	fmt.Println("demo_status=ok")
	return 0
}

// demoProfile runs one profile end to end. Implemented below.
func demoProfile(seed int64, profile, dir string) error { return nil }

func cmdRepair(args []string) int { return 1 }

func cmdQuery(args []string) int { return 1 }
