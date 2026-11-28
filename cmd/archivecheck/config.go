package main

import (
	"time"

	"archivecheck/internal/media"
)

// demoConfig is the validated form of the demo command line.
type demoConfig struct {
	Seed        int64
	Tracks      int
	Frames      int
	Queue       int
	SlowCon     time.Duration
	FaultSet    string
	Out         string
	SampleRate  int64
	SegmentSize int
	BudgetBytes int64
	Keyframes   int
}

// Defaults mirror the acceptance command. Budget is the 64MiB ceiling that
// peak_buffer must never exceed.
const (
	defaultSampleRate  = int64(24)
	defaultSegmentSize = 100
	defaultBudget      = int64(64 << 20)
	defaultKeyframes   = 256
	maxTracks          = 8
	maxFrames          = 240000
	maxBudget          = int64(512 << 20)
)

func validateDemo(c demoConfig) (demoConfig, error) {
	if c.FaultSet != "all" && c.FaultSet != "none" {
		return c, usagef("--fault-set must be all or none, got %q", c.FaultSet)
	}
	if c.Out == "" {
		return c, usagef("--out is required")
	}
	if c.Tracks < 1 || c.Tracks > maxTracks {
		return c, usagef("--tracks must be in [1,%d], got %d", maxTracks, c.Tracks)
	}
	if c.Frames < 1 || c.Frames > maxFrames {
		return c, usagef("--frames must be in [1,%d], got %d", maxFrames, c.Frames)
	}
	if c.Queue < 1 || c.Queue > 64 {
		return c, usagef("--queue must be in [1,64], got %d", c.Queue)
	}
	if c.SlowCon < 0 || c.SlowCon > 10*time.Second {
		return c, usagef("--slow-consumer out of range: %v", c.SlowCon)
	}
	if c.SampleRate <= 0 || c.SampleRate > media.NanosPerSecond {
		return c, usagef("--sample-rate invalid: %d", c.SampleRate)
	}
	if c.SegmentSize <= 0 || c.SegmentSize > c.Frames {
		return c, usagef("--segment frames must be in [1,%d]", c.Frames)
	}
	if c.BudgetBytes <= 0 || c.BudgetBytes > maxBudget {
		return c, usagef("--budget must be in (0,%d] bytes", maxBudget)
	}
	if c.Keyframes <= 0 {
		c.Keyframes = defaultKeyframes
	}
	if c.Keyframes > c.Frames {
		c.Keyframes = c.Frames
	}
	return c, nil
}
