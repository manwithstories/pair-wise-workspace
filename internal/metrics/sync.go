// Package metrics computes audio/video synchronisation error and latency
// percentiles from exact time positions. Percentiles are computed on
// sorted integer samples so results are deterministic across runs.
package metrics

import (
	"sort"

	"mediascan/internal/clock"
	"mediascan/internal/fault"
	"mediascan/internal/metadata"
)

// Pair is one audio/video timestamp comparison in microseconds.
type Pair struct {
	VideoMicros int64
	AudioMicros int64
	// AbsError is |audio - video| in microseconds; the authoritative value.
	AbsError int64
	// VideoTrack, AudioTrack identify the contributing tracks.
	VideoTrack  uint32
	AudioTrack  uint32
	VideoSample int
	AudioSample int
}

// SyncReport summarises audio/video alignment.
type SyncReport struct {
	Pairs []Pair
	// P50, P95, P99 and Max are the absolute-error percentiles in micros.
	P50, P95, P99, Max int64
	// Mean is the integer mean absolute error in micros.
	Mean int64
	// Within40ms counts pairs at or below the 40 ms acceptance bound.
	Within40ms int
	// ThresholdMicros is the acceptance bound used for Within40ms.
	ThresholdMicros int64
}

// DefaultSyncThresholdMicros is the 40 ms A/V tolerance used by the
// acceptance criteria.
const DefaultSyncThresholdMicros int64 = 40_000

// PairsFromTimelines matches video event or sample timestamp with the
// nearest audio timestamp. It operates on metadata events that carry
// absolute microsecond positions and are already on the shared timeline.
func PairsFromEvents(events []metadata.Event) []Pair {
	var video, audio []metadata.Event
	for _, ev := range events {
		switch {
		case ev.Kind == metadata.KindSEI:
			video = append(video, ev)
		case ev.Kind == metadata.KindID3:
			audio = append(audio, ev)
		}
	}
	return matchTimestamps(video, audio)
}

// PairsFromSamples matches every video sample DTS with the audio sample
// whose DTS is nearest after scaling both to microseconds using exact
// integer arithmetic.
func PairsFromSamples(video, audio *TrackTimeline) []Pair {
	if video == nil || audio == nil {
		return nil
	}
	a := audio.PointsMicros()
	if len(a) == 0 {
		return nil
	}
	v := video.PointsMicros()
	pairs := make([]Pair, 0, len(v))
	for i, vm := range v {
		j := nearest(a, vm)
		pairs = append(pairs, Pair{
			VideoMicros: vm, AudioMicros: a[j],
			AbsError:   abs64(a[j] - vm),
			VideoTrack: video.TrackID, AudioTrack: audio.TrackID,
			VideoSample: i + 1, AudioSample: j + 1,
		})
	}
	return pairs
}

// TrackTimeline holds a track's per-sample DTS converted exactly.
type TrackTimeline struct {
	TrackID   uint32
	Timescale int64
	DTS       []int64 // exact DTS ticks
}

// PointsMicros returns the DTS values truncated to microseconds.
func (t *TrackTimeline) PointsMicros() []int64 {
	out := make([]int64, len(t.DTS))
	for i, d := range t.DTS {
		out[i] = d * 1_000_000 / t.Timescale
	}
	return out
}

func matchTimestamps(video, audio []metadata.Event) []Pair {
	if len(video) == 0 || len(audio) == 0 {
		return nil
	}
	times := make([]int64, len(audio))
	for i, ev := range audio {
		times[i] = ev.Point.Micros
	}
	pairs := make([]Pair, 0, len(video))
	for _, ev := range video {
		j := nearest(times, ev.Point.Micros)
		pairs = append(pairs, Pair{
			VideoMicros: ev.Point.Micros, AudioMicros: times[j],
			AbsError:   abs64(times[j] - ev.Point.Micros),
			VideoTrack: ev.TrackID, AudioTrack: audio[j].TrackID,
		})
	}
	return pairs
}

// nearest returns the index of the value in sorted xs closest to target.
func nearest(xs []int64, target int64) int {
	i := sort.Search(len(xs), func(k int) bool { return xs[k] >= target })
	if i == 0 {
		return 0
	}
	if i == len(xs) {
		return len(xs) - 1
	}
	if xs[i]-target < target-xs[i-1] {
		return i
	}
	return i - 1
}

// Summarize computes percentiles over the pair errors.
func Summarize(pairs []Pair) SyncReport {
	rep := SyncReport{Pairs: pairs, ThresholdMicros: DefaultSyncThresholdMicros}
	if len(pairs) == 0 {
		return rep
	}
	errs := make([]int64, len(pairs))
	var sum int64
	for i, p := range pairs {
		errs[i] = p.AbsError
		sum += p.AbsError
		if p.AbsError <= DefaultSyncThresholdMicros {
			rep.Within40ms++
		}
	}
	sort.Slice(errs, func(i, j int) bool { return errs[i] < errs[j] })
	rep.P50 = percentile(errs, 50)
	rep.P95 = percentile(errs, 95)
	rep.P99 = percentile(errs, 99)
	rep.Max = errs[len(errs)-1]
	rep.Mean = sum / int64(len(errs))
	return rep
}

// percentile uses the nearest-rank method on a sorted slice, returning
// microseconds exactly.
func percentile(sorted []int64, p int) int64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := (p*len(sorted) + 99) / 100 // ceil(p/100 * n)
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// LatencySamples records per-stage wall-clock durations in microseconds.
type LatencySamples struct {
	values []int64
}

// Add records one duration.
func (l *LatencySamples) Add(micros int64) { l.values = append(l.values, micros) }

// AddDuration records a clock.Duration.
func (l *LatencySamples) AddDuration(d clock.Duration) {
	if m, err := d.Micros(); err == nil {
		l.values = append(l.values, m)
	}
}

// Len returns the number of samples.
func (l *LatencySamples) Len() int { return len(l.values) }

// Percentile returns the nearest-rank percentile.
func (l *LatencySamples) Percentile(p int) int64 {
	cp := append([]int64(nil), l.values...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	return percentile(cp, p)
}

// Max returns the largest sample.
func (l *LatencySamples) Max() int64 {
	var m int64
	for _, v := range l.values {
		if v > m {
			m = v
		}
	}
	return m
}

// FaultsFromSync reports pairs that exceed the threshold as located, time
// based faults so the pipeline can surface them beside structural damage.
func FaultsFromSync(rep SyncReport) []fault.Fault {
	if len(rep.Pairs) == 0 {
		return nil
	}
	var out []fault.Fault
	for _, p := range rep.Pairs {
		if p.AbsError <= rep.ThresholdMicros {
			continue
		}
		out = append(out, fault.New(fault.KindMetadata,
			"audio/video drift exceeds the 40 ms tolerance").
			At(p.VideoTrack, "vide", fault.ByteRange{}).
			AtTime(fault.TimePos{Micros: p.VideoMicros, Valid: true}))
	}
	return out
}
