package scan

import (
	"fmt"

	"mediascan/internal/fault"
)

// KeyframeReport summarises the sync-sample spacing of one track.
type KeyframeReport struct {
	TrackID     uint32
	Handler     string
	SyncSamples int
	// Intervals are the gaps between consecutive keyframes, in track ticks.
	Intervals []uint64
	// MinTicks, MaxTicks and MedianTicks describe those intervals.
	MinTicks    uint64
	MaxTicks    uint64
	MedianTicks uint64
	// LongestGapStart is the DTS of the keyframe that opens the longest gap.
	LongestGapStart uint64
	LongestGapBytes fault.ByteRange
	// MissingMarker is set when no sync table exists but the track has
	// samples, so every sample is assumed sync.
	MissingMarker bool
	// ZeroDurationGaps counts keyframes whose own duration is zero.
	ZeroDurationGaps int
	// Wraparound is set when DTS decreased between samples, implying the
	// sample table wrapped a 32-bit field.
	Wraparound bool
}

// MaxKeyframeIntervalTicks is the default anomaly threshold: a gap longer
// than this many seconds is reported as an abnormal keyframe interval.
const defaultKeyframeGapTicks = 10 // seconds

// analyzeKeyframes reports sync spacing. A gap is flagged when it exceeds
// thresholdTicks (0 selects the 10-second default) or when the track lacks
// a sync table.
func analyzeKeyframes(tr Track) (KeyframeReport, []fault.Fault) {
	rep := KeyframeReport{TrackID: tr.ID, Handler: tr.Handler}
	var faults []fault.Fault

	if len(tr.Samples) == 0 {
		return rep, faults
	}
	if tr.Timescale == 0 {
		return rep, faults
	}
	// Sync tables are only meaningful for video. Audio and text tracks
	// legitimately omit stss, so silence is not a missing marker there.
	checkMarker := tr.Handler == "vide"
	threshold := uint64(defaultKeyframeGapTicks) * uint64(tr.Timescale)

	var syncs []Sample
	for _, s := range tr.Samples {
		if s.Sync {
			syncs = append(syncs, s)
		}
		if s.Duration == 0 {
			rep.ZeroDurationGaps++
		}
	}
	if checkMarker && len(tr.Sync) == 0 {
		rep.MissingMarker = true
		faults = append(faults, fault.New(fault.KindMissingMarker,
			"no stss sync table; assuming every sample is a keyframe").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: tr.Trak.Offset, End: tr.Trak.End()}))
	}
	rep.SyncSamples = len(syncs)

	var prev uint64
	for i := 1; i < len(syncs); i++ {
		cur := syncs[i].DTS
		if cur < prev {
			rep.Wraparound = true
			faults = append(faults, fault.New(fault.KindKeyframe,
				fmt.Sprintf("decode timestamp wrapped from %d to %d", prev, cur)).
				At(tr.ID, tr.Handler, fault.ByteRange{Start: syncs[i].Offset, End: syncs[i].End()}).
				AtTime(fault.TimePosAt(int64(cur), int64(tr.Timescale))))
			prev = cur
			continue
		}
		gap := cur - prev
		rep.Intervals = append(rep.Intervals, gap)
		if gap > rep.MaxTicks {
			rep.MaxTicks = gap
			rep.LongestGapStart = prev
			rep.LongestGapBytes = fault.ByteRange{Start: syncs[i-1].Offset, End: syncs[i].End()}
		}
		prev = cur
	}
	rep.MinTicks = minInterval(rep.Intervals)
	rep.MedianTicks = medianInterval(rep.Intervals)

	if rep.MaxTicks > threshold {
		faults = append(faults, fault.New(fault.KindKeyframe,
			fmt.Sprintf("keyframe gap %d ticks exceeds the %d-tick threshold", rep.MaxTicks, threshold)).
			At(tr.ID, tr.Handler, rep.LongestGapBytes).
			AtTime(fault.TimePosAt(int64(rep.LongestGapStart), int64(tr.Timescale))))
	}
	if rep.ZeroDurationGaps > 0 && len(syncs) > 0 {
		faults = append(faults, fault.New(fault.KindZeroDuration,
			fmt.Sprintf("%d samples have zero duration", rep.ZeroDurationGaps)).
			At(tr.ID, tr.Handler, fault.ByteRange{Start: tr.Trak.Offset, End: tr.Trak.End()}))
	}
	return rep, faults
}

func minInterval(xs []uint64) uint64 {
	if len(xs) == 0 {
		return 0
	}
	m := xs[0]
	for _, x := range xs[1:] {
		if x < m {
			m = x
		}
	}
	return m
}

func medianInterval(xs []uint64) uint64 {
	if len(xs) == 0 {
		return 0
	}
	cp := append([]uint64(nil), xs...)
	// Insertion sort keeps allocation bounded for the small interval sets.
	for i := 1; i < len(cp); i++ {
		v := cp[i]
		j := i - 1
		for j >= 0 && cp[j] > v {
			cp[j+1] = cp[j]
			j--
		}
		cp[j+1] = v
	}
	return cp[len(cp)/2]
}
