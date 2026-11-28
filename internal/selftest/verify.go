package selftest

import (
	"github.com/clearliu/archivectl/clock"
	"github.com/clearliu/archivectl/transport"
)

// VerifyOverLimit applies the over-limit damage plan to one segment's bytes
// under a deterministic seed and returns the unrecoverable fault when the
// recovery budget is exceeded. It backs the `archivectl verify` subcommand
// and the exit-code-3 contract without requiring FFmpeg.
func VerifyOverLimit(seed int64, raw []byte) error {
	eng := newEngine(seed)
	_, _, _, ferr := eng.transportSegment(seed, raw, transport.OverLimitPlan())
	return ferr
}

// VerifyRecoverable applies the in-budget plan and returns nil only when
// every byte round-trips, exposing the same sender/receiver path used by
// the recovered selftest lane.
func VerifyRecoverable(seed int64, raw []byte) error {
	eng := newEngine(seed)
	got, _, _, ferr := eng.transportSegment(seed, raw, transport.DefaultRecoverablePlan())
	if ferr != nil {
		return ferr
	}
	if !bytesEqual(got, raw) {
		return clock.NewFault(clock.FaultUnrecoverable, -1, "selftest",
			"recoverable plan failed to restore source bytes")
	}
	return nil
}
