//go:build darwin

package pipeline

import "syscall"

// peakRSSMB reads the peak resident set. Darwin reports Maxrss in bytes.
func peakRSSMB() (int64, bool) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0, false
	}
	return int64(ru.Maxrss) / (1 << 20), true
}
