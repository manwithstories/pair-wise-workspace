package main

import (
	"errors"
	"strconv"
	"strings"

	"archivist/internal/demo"
)

// Exit codes mirror the pipeline's terminal classification.
const (
	ExitOK            = 0
	ExitInvalidInput  = 2
	ExitUnrecovered   = 3
	ExitClockBoundary = 4
)

// options is the parsed demo command line.
type options struct {
	seed      int64
	frames    int
	rates     int
	repeat    int
	faultSets []demo.FaultSet
}

func parseArgs(args []string) (options, error) {
	o := options{repeat: 1, frames: 240, rates: 3}
	values := map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			return o, errors.New("unexpected token " + a)
		}
		key := strings.TrimPrefix(a, "--")
		if i+1 >= len(args) {
			return o, errors.New("missing value for " + a)
		}
		values[key] = args[i+1]
		i++
	}
	if v, ok := values["seed"]; ok {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return o, errors.New("--seed must be an integer")
		}
		o.seed = n
	}
	if v, ok := values["frames"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return o, errors.New("--frames must be a positive integer")
		}
		o.frames = n
	}
	if v, ok := values["rates"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 4 {
			return o, errors.New("--rates must be between 1 and 4")
		}
		o.rates = n
	}
	if v, ok := values["repeat"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return o, errors.New("--repeat must be a positive integer")
		}
		o.repeat = n
	}
	raw, ok := values["fault-set"]
	if !ok || raw == "" {
		return o, errors.New("--fault-set is required")
	}
	known := map[demo.FaultSet]bool{
		demo.FaultNormal: true, demo.FaultTruncated: true, demo.FaultCorrupt: true,
		demo.FaultMissingIndex: true, demo.FaultOverBudget: true,
	}
	for _, name := range strings.Split(raw, ",") {
		fs := demo.FaultSet(strings.TrimSpace(name))
		if !known[fs] {
			return o, errors.New("unknown fault set: " + name)
		}
		o.faultSets = append(o.faultSets, fs)
	}
	return o, nil
}
