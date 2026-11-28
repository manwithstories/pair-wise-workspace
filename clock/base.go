// Package clock defines the shared signed-nanosecond time base used by
// every subsystem of the archive pipeline. EBML block timestamps,
// rendition alignment windows and HLS segment durations are all expressed
// through the types in this package so that no component ever invents its
// own time unit.
package clock

// Nanosecond is the canonical signed time unit across the pipeline.
// It is signed on purpose: cold-archive recovery must be able to represent
// and reject negative block times instead of silently wrapping them.
type Nanosecond int64

// Scale constants used when converting between source tick grids and the
// canonical nanosecond grid.
const (
	NanosecondsPerMicrosecond = 1_000
	NanosecondsPerMillisecond = 1_000_000
	NanosecondsPerSecond      = 1_000_000_000

	// DefaultTimecodeScale is the Matroska default: one tick = one
	// millisecond (1_000_000 nanoseconds).
	DefaultTimecodeScale uint64 = 1_000_000
)

// FromScale converts a raw tick count into nanoseconds given the source
// timecode scale (nanoseconds per tick). A zero scale is treated as the
// Matroska default to stay robust against truncated headers.
func FromScale(ticks int64, scale uint64) Nanosecond {
	if scale == 0 {
		scale = DefaultTimecodeScale
	}
	return Nanosecond(ticks * int64(scale))
}

// Clock maps one source's tick grid onto the shared nanosecond grid.
type Clock struct {
	// TimecodeScale is the number of nanoseconds per source tick.
	TimecodeScale uint64
}

// DefaultClock returns a millisecond-grid Matroska clock.
func DefaultClock() Clock { return Clock{TimecodeScale: DefaultTimecodeScale} }

// ToNanos normalizes a source tick value to signed nanoseconds.
func (c Clock) ToNanos(ticks int64) Nanosecond {
	return FromScale(ticks, c.TimecodeScale)
}

// Seconds returns the duration as fractional seconds.
func (n Nanosecond) Seconds() float64 {
	return float64(n) / float64(NanosecondsPerSecond)
}

// HLSSeconds renders the duration as the float-seconds value expected by
// m3u8 EXTINF tags.
func (n Nanosecond) HLSSeconds() float64 { return n.Seconds() }

// Milliseconds returns the duration truncated to whole milliseconds.
func (n Nanosecond) Milliseconds() int64 {
	return int64(n) / NanosecondsPerMillisecond
}

// Abs returns the absolute duration.
func (n Nanosecond) Abs() Nanosecond {
	if n < 0 {
		return -n
	}
	return n
}

// TrackEvent is one timestamped observation on an interleaved track,
// already normalized onto the shared nanosecond grid.
type TrackEvent struct {
	Track    uint32
	At       Nanosecond
	Keyframe bool
}

// trackSpan records the monotonic envelope of one track.
type trackSpan struct {
	first, last Nanosecond
	seen        bool
}

// Timeline normalizes interleaved tracks onto signed nanoseconds and
// validates the three cold-archive failure modes: negative block time,
// time wrap-around (non-monotonic ticks) and cross-track duration conflict.
// It is a streaming accumulator: memory is proportional to the number of
// distinct tracks, not the number of blocks.
type Timeline struct {
	spans    map[uint32]*trackSpan
	Negative bool
	// WrapAt is the first event index where a track ticked backwards, or -1.
	WrapAt        int64
	conflictDrift Nanosecond
	eventCount    int64
}

// NewTimeline returns an empty, reusable Timeline.
func NewTimeline() *Timeline {
	return &Timeline{spans: make(map[uint32]*trackSpan), WrapAt: -1}
}

// Observe feeds one normalized event. Validation is incremental: the
// first violation of each kind is latched and returned as a typed Fault,
// but the caller may keep feeding events to enumerate further damage.
func (t *Timeline) Observe(ev TrackEvent) error {
	t.eventCount++
	if ev.At < 0 && !t.Negative {
		t.Negative = true
		return NewFault(FaultInvalidInput, -1, "clock", "track %d presents negative time %dns", ev.Track, ev.At)
	}
	s := t.spans[ev.Track]
	if s == nil {
		s = &trackSpan{first: ev.At, last: ev.At, seen: true}
		t.spans[ev.Track] = s
		return nil
	}
	if ev.At < s.last && t.WrapAt < 0 {
		t.WrapAt = t.eventCount - 1
		return NewFault(FaultInvalidInput, -1, "clock",
			"track %d wraps backwards: %dns -> %dns at event %d", ev.Track, s.last, ev.At, t.WrapAt)
	}
	if ev.At > s.last {
		s.last = ev.At
	}
	return nil
}

// DurationConflict verifies that every track spans the same envelope
// within tolerance. It returns a Fault carrying the observed drift when
// two tracks disagree; callers run it once the segment is fully observed.
func (t *Timeline) DurationConflict(tolerance Nanosecond) error {
	var minSpan, maxSpan Nanosecond
	first := true
	for _, s := range t.spans {
		span := (s.last - s.first).Abs()
		if first {
			minSpan, maxSpan = span, span
			first = false
			continue
		}
		if span < minSpan {
			minSpan = span
		}
		if span > maxSpan {
			maxSpan = span
		}
	}
	if drift := maxSpan - minSpan; drift > tolerance {
		t.conflictDrift = drift
		return NewFault(FaultInvalidInput, -1, "clock",
			"track duration conflict: spans differ by %dns beyond tolerance %dns", drift, tolerance)
	}
	return nil
}

// TrackCount reports how many distinct tracks were observed.
func (t *Timeline) TrackCount() int { return len(t.spans) }

// Span returns the first/last timestamp of one track and whether it exists.
func (t *Timeline) Span(track uint32) (first, last Nanosecond, ok bool) {
	s := t.spans[track]
	if s == nil {
		return 0, 0, false
	}
	return s.first, s.last, true
}

// ConflictDrift returns the drift recorded by the last DurationConflict call.
func (t *Timeline) ConflictDrift() Nanosecond { return t.conflictDrift }
