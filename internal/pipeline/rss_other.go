//go:build !darwin && !linux

package pipeline

// peakRSSMB is unavailable on this platform.
func peakRSSMB() (int64, bool) { return 0, false }
