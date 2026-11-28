package media

// SilenceConfig parameterizes audio silence detection. All durations are
// microseconds; the threshold is linear PCM amplitude in [0,1].
type SilenceConfig struct {
	// AmplitudeThreshold: any sample whose absolute normalized amplitude is
	// at or below it counts as silent.
	AmplitudeThreshold float64
	// MinDurationUs is the shortest interval reported as silence; shorter
	// gaps are absorbed into surrounding audio.
	MinDurationUs int64
	// MergeGapUs: silent runs separated by audio shorter than this are
	// merged, mirroring cross-decode-block coalescing.
	MergeGapUs int64
}

// DefaultSilenceConfig returns production thresholds.
func DefaultSilenceConfig() SilenceConfig {
	return SilenceConfig{AmplitudeThreshold: 0.01, MinDurationUs: 200_000, MergeGapUs: 100_000}
}

// AudioBlock is one decoded, time-stamped chunk of PCM samples. Samples are
// interleaved mono-equivalent maxima: each entry is the peak absolute
// amplitude across channels for one sample frame, normalized to [0,1].
type AudioBlock struct {
	StartUs   int64
	FrameStep int64 // microseconds per sample frame (>0)
	Peaks     []float64
}

// EndUs returns the exclusive end of a decoded block.
func (b AudioBlock) EndUs() (int64, bool) {
	if len(b.Peaks) == 0 {
		return b.StartUs, true
	}
	span, ok := mulDiv(int64(len(b.Peaks)), b.FrameStep, 1)
	if !ok {
		return 0, false
	}
	return AddUs(b.StartUs, span)
}

// silenceRun is one contiguous interval of uniform audible/silent state.
type silenceRun struct {
	start, end int64
	silent     bool
}

// DetectSilence consumes decoded blocks (possibly arriving in arbitrary
// decode order) and returns merged silence spans in ascending time order.
// Cross-block silence is coalesced: a silent run ending at one block edge
// continues into the next when no audible sample intervenes.
func DetectSilence(blocks []AudioBlock, cfg SilenceConfig) ([]SilenceSpan, error) {
	if cfg.AmplitudeThreshold < 0 || cfg.MinDurationUs < 0 || cfg.MergeGapUs < 0 {
		return nil, NewError(StageSilence, KindArgument, "negative silence parameter")
	}
	// Build a merged, sorted run of (start,end,silent) intervals using only
	// integer microsecond boundaries derived from FrameStep.
	var runs []silenceRun
	for _, blk := range blocks {
		if blk.FrameStep <= 0 {
			return nil, NewError(StageSilence, KindTimestamp, "non-positive frame step")
		}
		cur := blk.StartUs
		for _, peak := range blk.Peaks {
			nxt, ok := AddUs(cur, blk.FrameStep)
			if !ok {
				return nil, NewError(StageSilence, KindTimestamp, "audio timestamp overflow")
			}
			s := peak <= cfg.AmplitudeThreshold
			if n := len(runs); n > 0 && runs[n-1].silent == s && runs[n-1].end == cur {
				runs[n-1].end = nxt
			} else {
				runs = append(runs, silenceRun{start: cur, end: nxt, silent: s})
			}
			cur = nxt
		}
	}
	runs = mergeAdjacentRuns(runs)
	runs = mergeShortGapRuns(runs, cfg.MergeGapUs)
	return filterMinDurationRuns(runs, cfg.MinDurationUs), nil
}

// mergeAdjacentRuns fuses abutting runs sharing the same state.
func mergeAdjacentRuns(in []silenceRun) []silenceRun {
	if len(in) < 2 {
		return in
	}
	out := in[:1]
	for _, r := range in[1:] {
		last := &out[len(out)-1]
		if last.silent == r.silent && last.end == r.start {
			last.end = r.end
			continue
		}
		out = append(out, r)
	}
	return out
}

// mergeShortGapRuns turns audible runs shorter than MergeGapUs, sandwiched
// between silence, into silence — the cross-block coalescing rule.
func mergeShortGapRuns(in []silenceRun, gap int64) []silenceRun {
	out := make([]silenceRun, len(in))
	copy(out, in)
	for i := 1; i < len(out)-1; i++ {
		r := &out[i]
		if r.silent || (r.end-r.start) > gap {
			continue
		}
		if out[i-1].silent && out[i+1].silent {
			r.silent = true
		}
	}
	return mergeAdjacentRuns(out)
}

// filterMinDurationRuns keeps silent runs meeting the minimum-length policy.
func filterMinDurationRuns(in []silenceRun, minDur int64) []SilenceSpan {
	var spans []SilenceSpan
	for _, r := range in {
		if r.silent && r.end-r.start >= minDur {
			spans = append(spans, SilenceSpan{StartUs: r.start, EndUs: r.end})
		}
	}
	return spans
}
