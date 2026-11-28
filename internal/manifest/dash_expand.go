package manifest

import (
	"strconv"

	"relayforge/internal/timebase"
)

func expandTimeline(source, baseDir, repID string, tpl mpdSegmentTemplate, timescale int64,
	pto timebase.Duration, startNumber int64, track string, lim Limits) ([]Segment, error) {
	var segments []Segment
	var cursorTicks int64
	number := startNumber
	seenStart := map[timebase.Instant]int64{}
	for _, s := range tpl.SegmentTimeline.Entries {
		if s.T != "" {
			t, err := strconv.ParseInt(s.T, 10, 64)
			if err != nil || t < 0 {
				return nil, timebase.New(timebase.StageParse, "dash-timeline-t",
					"%s: Representation %q timeline t=%q is invalid", source, repID, s.T).
					WithLocation(track, repID, number)
			}
			cursorTicks = t
		}
		dTicks, err := strconv.ParseInt(s.D, 10, 64)
		if err != nil || dTicks <= 0 {
			return nil, timebase.New(timebase.StageParse, "dash-duration-invalid",
				"%s: Representation %q has non-positive duration d=%q", source, repID, s.D).
				WithLocation(track, repID, number)
		}
		repeat := int64(0)
		if s.R != "" {
			r, err := strconv.ParseInt(s.R, 10, 64)
			if err != nil || r < 0 {
				return nil, timebase.New(timebase.StageParse, "dash-timeline-repeat",
					"%s: Representation %q r=%q is unsupported (only r>=0)", source, repID, s.R).
					WithLocation(track, repID, number)
			}
			repeat = r
		}
		dur, err := timebase.FromTicks(dTicks, timescale)
		if err != nil {
			return nil, enrichFault(err, track, repID, number)
		}
		for k := int64(0); k <= repeat; k++ {
			if len(segments) >= lim.Segments {
				return nil, timebase.New(timebase.StageParse, "dash-segments-limit",
					"%s: Representation %q exceeds %d segments", source, repID, lim.Segments).
					WithLocation(track, repID, number)
			}
			startTicks := cursorTicks
			startNs, err := timebase.FromTicks(startTicks, timescale)
			if err != nil {
				return nil, enrichFault(err, track, repID, number)
			}
			if startNs < pto {
				return nil, timebase.New(timebase.StageParse, "dash-negative-start",
					"%s: Representation %q segment %d starts before presentationTimeOffset", source, repID, number).
					WithLocation(track, repID, number)
			}
			start := timebase.Instant(startNs - pto)
			if prev, dup := seenStart[start]; dup {
				return nil, timebase.New(timebase.StageParse, "dash-seq-duplicate",
					"%s: Representation %q segment %d repeats start %d (previous number %d)",
					source, repID, number, int64(start), prev).WithLocation(track, repID, number)
			}
			seenStart[start] = number
			uri, err := segmentRef(source, baseDir, repID, tpl.Media, number, startTicks, 0)
			if err != nil {
				return nil, enrichFault(err, track, repID, number)
			}
			segments = append(segments, Segment{Number: number, Start: start, Duration: dur, URI: uri})
			number++
			cursorTicks += dTicks
		}
	}
	return segments, nil
}

func expandFixedDuration(source, baseDir, repID string, tpl mpdSegmentTemplate, timescale int64,
	pto timebase.Duration, startNumber int64, track string, periodDuration timebase.Duration, lim Limits) ([]Segment, error) {
	dTicks, err := strconv.ParseInt(tpl.Duration, 10, 64)
	if err != nil || dTicks <= 0 {
		return nil, timebase.New(timebase.StageParse, "dash-duration-invalid",
			"%s: Representation %q has non-positive duration %q", source, repID, tpl.Duration).
			WithLocation(track, repID, 0)
	}
	dur, err := timebase.FromTicks(dTicks, timescale)
	if err != nil {
		return nil, enrichFault(err, track, repID, 0)
	}
	if dur <= 0 {
		return nil, timebase.New(timebase.StageParse, "dash-duration-invalid",
			"%s: Representation %q duration rounds to zero", source, repID).
			WithLocation(track, repID, 0)
	}
	// With a fixed @duration the Period span is covered from its own start;
	// presentationTimeOffset only shifts the media ticks used by $Time$.
	count := int64(periodDuration / dur)
	if periodDuration%dur != 0 {
		count++ // trailing partial segment
	}
	if count == 0 {
		return nil, timebase.New(timebase.StageParse, "dash-empty",
			"%s: Representation %q duration %d ns is shorter than one segment", source, repID, int64(periodDuration)).
			WithLocation(track, repID, startNumber)
	}
	if count > int64(lim.Segments) {
		return nil, timebase.New(timebase.StageParse, "dash-segments-limit",
			"%s: Representation %q would need %d segments, limit %d", source, repID, count, lim.Segments).
			WithLocation(track, repID, startNumber)
	}
	segments := make([]Segment, 0, count)
	for i := int64(0); i < count; i++ {
		number := startNumber + i
		start := timebase.Instant(int64(dur) * i)
		segmentDur := dur
		if remain := periodDuration - timebase.Duration(int64(dur)*i); remain < segmentDur {
			segmentDur = remain
		}
		mediaTicks := nsToTicks(int64(pto)+int64(start), timescale)
		if mediaTicks < 0 {
			return nil, timebase.New(timebase.StageParse, "dash-time-overflow",
				"%s: Representation %q segment %d start overflows ticks", source, repID, number).
				WithLocation(track, repID, number)
		}
		uri, err := segmentRef(source, baseDir, repID, tpl.Media, number, mediaTicks, 0)
		if err != nil {
			return nil, enrichFault(err, track, repID, number)
		}
		segments = append(segments, Segment{Number: number, Start: start, Duration: segmentDur, URI: uri})
	}
	return segments, nil
}

// nsToTicks converts integer nanoseconds back to ticks for the $Time$
// template identifier. The product is guarded; an overflowing start time is
// reported as -1 and rejected by segmentRef's caller.
func nsToTicks(ns, timescale int64) int64 {
	if ns < 0 || (ns != 0 && timescale > (1<<62)/ns) {
		return -1
	}
	return (ns*timescale + 500_000_000) / 1_000_000_000
}
