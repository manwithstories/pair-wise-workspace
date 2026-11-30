//go:build linux

package pipeline

import "syscall"

// peakRSSMB reads the peak resident set. Linux reports Maxrss in kilobytes.
func peakRSSMB() (int64, bool) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0, false
	}
	return int64(ru.Maxrss) / 1024, true
}
