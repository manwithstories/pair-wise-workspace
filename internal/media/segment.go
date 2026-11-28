package media

// SegmentConfig controls cut planning. All durations are in microseconds.
type SegmentConfig struct {
	// CutIntervalUs is the target segment length on the presentation
	// timeline; boundaries land on exact integer microseconds.
	CutIntervalUs int64
}

// DefaultSegmentConfig returns production cut settings (2 s segments).
func DefaultSegmentConfig() SegmentConfig { return SegmentConfig{CutIntervalUs: 2_000_000} }

// PlannedSegment is a cut produced before analysis runs.
type PlannedSegment struct {
	ID         string
	Source     string
	TrackIndex int
	Range      TimeRange
}

// PlanSegments walks one normalized track's presentation duration in exact
// microsecond steps. Boundaries are computed with integer arithmetic only;
// any timestamp that cannot fit int64 aborts with a timestamp-overflow
// error instead of silently wrapping.
func PlanSegments(source string, tm TrackMeta, norm *Normalization, cfg SegmentConfig) ([]PlannedSegment, error) {
	if cfg.CutIntervalUs <= 0 {
		return nil, NewError(StageSegment, KindArgument, "cut interval must be positive").WithSource(source)
	}
	duration := tm.DurationUs
	if duration <= 0 {
		// Derive from packet-less metadata fallback: nothing to cut.
		return nil, nil
	}
	var out []PlannedSegment
	var start int64
	idx := 0
	for start < duration {
		end, ok := AddUs(start, cfg.CutIntervalUs)
		if !ok {
			return nil, NewError(StageSegment, KindTimestamp,
				"segment end overflowed int64").WithSource(source).withTrack(tm.Index).
				WithRange(TimeRange{StartUs: start, EndUs: duration})
		}
		if end > duration {
			end = duration
		}
		out = append(out, PlannedSegment{
			ID:         segmentID(source, tm.Index, idx),
			Source:     source,
			TrackIndex: tm.Index,
			Range:      TimeRange{StartUs: start, EndUs: end},
		})
		idx++
		start = end
	}
	return out, nil
}

// MapPacketToUs converts a demuxed packet timestamp in the stream's rational
// time base into the pipeline microsecond base with overflow detection.
func MapPacketToUs(tm TrackMeta, pts, durationTicks int64) (startUs, endUs int64, err *Error) {
	start, ok := tm.TimeBase.ToUs(pts)
	if !ok {
		return 0, 0, NewError(StageSegment, KindTimestamp,
			"packet pts overflowed microsecond base").withTrack(tm.Index)
	}
	dur, ok := tm.TimeBase.ToUs(durationTicks)
	if !ok {
		return 0, 0, NewError(StageSegment, KindTimestamp,
			"packet duration overflowed microsecond base").withTrack(tm.Index).
			WithRange(TimeRange{StartUs: start})
	}
	end, ok := AddUs(start, dur)
	if !ok {
		return 0, 0, NewError(StageSegment, KindTimestamp,
			"packet end overflowed int64").withTrack(tm.Index).
			WithRange(TimeRange{StartUs: start})
	}
	return start, end, nil
}

// segmentID is deterministic from source, track and ordinal.
func segmentID(source string, track, idx int) string {
	return safeBase(source) + "-t" + itoa(track) + "-s" + itoa(idx)
}

// safeBase strips a directory and extension to keep IDs compact but unique
// per source file name.
func safeBase(p string) string {
	name := p
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' || p[i] == '\\' {
			name = p[i+1:]
			break
		}
	}
	for i := len(name) - 1; i >= 0; i-- {
		if name[i] == '.' {
			return name[:i]
		}
	}
	return name
}
