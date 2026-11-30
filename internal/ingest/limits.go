package ingest

import (
	"fmt"
)

// Resource limits from the operating constraints. A single segment may not
// exceed 2 GiB and the process may not exceed 512 MiB of resident memory.
const (
	MaxSegmentBytes int64 = 2 << 30        // 2 GiB
	MaxMemoryBytes  int64 = 512 << 20      // 512 MiB
	// MaxResidentFactor estimates the working set as a multiple of the input
	// size for the current implementation (capture + rebuilt + demuxed
	// samples + remuxed output). Payloads dominate each copy.
	MaxResidentFactor int64 = 8
)

// SegmentError reports a capture that exceeds the per-segment ceiling.
type SegmentError struct {
	Bytes int64
	Limit int64
}

// Error implements error.
func (e *SegmentError) Error() string {
	return fmt.Sprintf("ingest: segment of %d bytes exceeds the %d byte (2 GiB) ceiling", e.Bytes, e.Limit)
}

// MemoryError reports that processing the capture is projected to exceed the
// resident-memory ceiling.
type MemoryError struct {
	Bytes int64
	Limit int64
}

// Error implements error.
func (e *MemoryError) Error() string {
	return fmt.Sprintf("ingest: working set for a %d byte capture is projected above the %d byte (512 MiB) ceiling", e.Bytes, e.Limit)
}

// CheckLimits validates the capture size against both ceilings before any
// buffers are allocated. estimatedFactor overrides MaxResidentFactor when the
// caller knows a tighter bound; zero uses the default.
func CheckLimits(size int64, estimatedFactor int64) error {
	if size > MaxSegmentBytes {
		return &SegmentError{Bytes: size, Limit: MaxSegmentBytes}
	}
	if estimatedFactor <= 0 {
		estimatedFactor = MaxResidentFactor
	}
	if size*estimatedFactor > MaxMemoryBytes {
		return &MemoryError{Bytes: size * estimatedFactor, Limit: MaxMemoryBytes}
	}
	return nil
}
