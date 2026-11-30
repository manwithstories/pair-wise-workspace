package pipeline

import (
	"errors"
	"fmt"

	"mediad/internal/ingest"
)

// The demo keeps a handful of full-capture copies in memory (capture, rebuilt
// stream, demuxed samples, remuxed output). The pipeline reports a fixed
// factor of 8, which is conservative for this size mix.
const pipelineResidencyFactor int64 = 8

// checkResourceLimits refuses captures that cannot be processed within the
// 512 MiB resident-memory ceiling. The 2 GiB per-segment ceiling is enforced
// here as well, before any buffer is allocated.
func checkResourceLimits(size int64) error {
	if err := ingest.CheckLimits(size, pipelineResidencyFactor); err != nil {
		var seg *ingest.SegmentError
		if errors.As(err, &seg) {
			return inputf("%s", err)
		}
		return inputf("%s; rerun with a shorter --duration", err)
	}
	return nil
}

// memoryNote is exposed for diagnostics.
func memoryNote(size int64) string {
	return fmt.Sprintf("capture=%d bytes projected working set=%d bytes", size, size*pipelineResidencyFactor)
}
