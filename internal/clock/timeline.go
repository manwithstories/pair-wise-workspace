// Package clock unifies RTP media clocks with RTCP sender reports so that every
// stage works on one microsecond timeline. It unwraps 32-bit RTP timestamps,
// maps them onto the NTP domain and keeps track of regions whose mapping is
// unknown instead of inventing precise times.
package clock

import (
	"fmt"
	"math"
	"sort"
	"sync"

	"archivectl/internal/model"
	"archivectl/internal/rtpf"
)

// Kind is the media kind of a stream.
type Kind string

const (
	Video Kind = "video"
	Audio Kind = "audio"
)

// StreamSpec binds an SSRC to a media kind and RTP clock rate.
type StreamSpec struct {
	SSRC uint32
	Kind Kind
	Rate int
}

// Sample is a mapped media time. Uncertain marks times whose mapping was
// extrapolated without a sender report anchor.
type Sample struct {
	Us        int64
	Uncertain bool
	Known     bool
}

// Interval is a half open uncertain region on the unified timeline.
type Interval struct {
	FromUs int64  `json:"from_us"`
	ToUs   int64  `json:"to_us"`
	Stream string `json:"stream,omitempty"`
	Reason string `json:"reason"`
}

type senderReport struct {
	ntpUs    int64
	rtpTicks int64
}

type streamState struct {
	spec      StreamSpec
	started   bool
	lastTS    uint32
	lastTicks int64
	srs       []senderReport
	firstSRUs int64
	haveSR    bool
}

// unwrap converts a 32-bit RTP timestamp to a monotonic tick counter. It is
// safe across the 32-bit wraparound because the difference is taken as int32.
func (s *streamState) unwrap(ts uint32) int64 {
	if !s.started {
		s.started = true
		s.lastTS = ts
		s.lastTicks = 0
		return 0
	}
	s.lastTicks += int64(int32(ts - s.lastTS))
	s.lastTS = ts
	return s.lastTicks
}

// Timeline maps RTP timestamps onto a unified microsecond timeline.
type Timeline struct {
	mu        sync.Mutex
	streams   map[uint32]*streamState
	order     []uint32
	epochUs   int64
	haveEpoch bool
	finalized bool
	uncertain []Interval
	missing   []string
}

// New builds a timeline for the given stream specifications.
func New(specs []StreamSpec) *Timeline {
	t := &Timeline{streams: map[uint32]*streamState{}}
	for _, sp := range specs {
		if sp.Rate <= 0 {
			sp.Rate = 90000
		}
		t.streams[sp.SSRC] = &streamState{spec: sp}
		t.order = append(t.order, sp.SSRC)
	}
	return t
}

// HasStream reports whether an SSRC is configured.
func (t *Timeline) HasStream(ssrc uint32) bool {
	_, ok := t.streams[ssrc]
	return ok
}

// AddStream registers an SSRC discovered while scanning the input.
func (t *Timeline) AddStream(sp StreamSpec) {
	if sp.Rate <= 0 {
		sp.Rate = 90000
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.streams[sp.SSRC]; ok {
		return
	}
	t.streams[sp.SSRC] = &streamState{spec: sp}
	t.order = append(t.order, sp.SSRC)
}

// ObserveSR registers a sender report for its SSRC.
func (t *Timeline) ObserveSR(p *rtpf.Packet) {
	if p == nil || p.SR == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.streams[p.SSRC]
	if !ok {
		return
	}
	ticks := s.unwrap(p.SR.RTPTimestamp)
	ntpUs := NTPToMicros(p.SR.NTP)
	if !s.haveSR {
		s.haveSR = true
		s.firstSRUs = ntpUs
	}
	s.srs = append(s.srs, senderReport{ntpUs: ntpUs, rtpTicks: ticks})
	if !t.haveEpoch || ntpUs < t.epochUs {
		t.epochUs = ntpUs
		t.haveEpoch = true
	}
}

// NTPToMicros converts an NTP timestamp to microseconds since the NTP epoch.
func NTPToMicros(ntp uint64) int64 {
	sec := int64(ntp >> 32)
	frac := int64(ntp & 0xffffffff)
	return sec*1_000_000 + (frac*1_000_000)>>32
}

// Finalize computes the uncertain regions once every sender report has been
// observed. Streams without any report are entirely uncertain and named in the
// missing list so the caller can raise a missing_rtcp fault.
func (t *Timeline) Finalize() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finalized {
		return
	}
	t.finalized = true
	t.uncertain = nil
	t.missing = nil
	for _, ssrc := range t.order {
		s := t.streams[ssrc]
		if !s.haveSR {
			t.uncertain = append(t.uncertain, Interval{
				FromUs: 0,
				ToUs:   math.MaxInt64,
				Stream: string(s.spec.Kind),
				Reason: fmt.Sprintf("no RTCP sender report for ssrc %08x", ssrc),
			})
			t.missing = append(t.missing, fmt.Sprintf("%s/%08x", s.spec.Kind, ssrc))
			continue
		}
		before := s.firstSRUs - t.epochUs
		if before > 0 {
			t.uncertain = append(t.uncertain, Interval{
				FromUs: 0,
				ToUs:   before,
				Stream: string(s.spec.Kind),
				Reason: "no RTCP sender report before this point",
			})
		}
	}
	sort.Slice(t.uncertain, func(i, j int) bool {
		if t.uncertain[i].FromUs != t.uncertain[j].FromUs {
			return t.uncertain[i].FromUs < t.uncertain[j].FromUs
		}
		return t.uncertain[i].Stream < t.uncertain[j].Stream
	})
}

// MissingStreams lists the spec strings of streams without a sender report.
func (t *Timeline) MissingStreams() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.missing...)
}

// Map converts an RTP timestamp of the given SSRC to unified microseconds. When
// the stream has no sender report the returned sample is flagged uncertain.
func (t *Timeline) Map(ssrc uint32, ts uint32) Sample {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.streams[ssrc]
	if !ok {
		return Sample{}
	}
	ticks := s.unwrap(ts)
	if len(s.srs) == 0 {
		us := ticks * 1_000_000 / int64(s.spec.Rate)
		if t.haveEpoch {
			us += t.epochUs
		}
		return Sample{Us: us, Uncertain: true, Known: true}
	}
	idx := 0
	for i, sr := range s.srs {
		if sr.rtpTicks <= ticks {
			idx = i
		}
	}
	sr := s.srs[idx]
	delta := ticks - sr.rtpTicks
	us := sr.ntpUs + delta*1_000_000/int64(s.spec.Rate)
	if t.haveEpoch {
		us -= t.epochUs
	}
	return Sample{Us: us, Uncertain: ticks < s.srs[0].rtpTicks, Known: true}
}

// UncertainIntervals returns a sorted copy of the uncertain regions.
func (t *Timeline) UncertainIntervals() []Interval {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]Interval(nil), t.uncertain...)
}

// IsUncertain reports whether a unified time falls inside an uncertain region.
func (t *Timeline) IsUncertain(us int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, iv := range t.uncertain {
		if us >= iv.FromUs && us < iv.ToUs {
			return true
		}
	}
	return false
}

// EpochUs returns the NTP-derived epoch of the timeline.
func (t *Timeline) EpochUs() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.epochUs
}

// Rate returns the configured clock rate of a stream.
func (t *Timeline) Rate(ssrc uint32) (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.streams[ssrc]
	if !ok {
		return 0, false
	}
	return s.spec.Rate, true
}

// KindOf returns the configured media kind of a stream.
func (t *Timeline) KindOf(ssrc uint32) (Kind, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.streams[ssrc]
	if !ok {
		return "", false
	}
	return s.spec.Kind, true
}

// Specs returns the stream specifications in registration order.
func (t *Timeline) Specs() []StreamSpec {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]StreamSpec, 0, len(t.order))
	for _, ssrc := range t.order {
		out = append(out, t.streams[ssrc].spec)
	}
	return out
}

// RaiseMissingFaults feeds one missing_rtcp fault per unanchored stream.
func (t *Timeline) RaiseMissingFaults(fl *model.FaultLog) {
	t.mu.Lock()
	missing := append([]string(nil), t.missing...)
	t.mu.Unlock()
	for _, m := range missing {
		fl.Add(model.NewFault(model.ClassMissingRTCP, nil, "no sender report for "+m))
	}
}

// Describe renders the timeline configuration for terminal output.
func (t *Timeline) Describe() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := ""
	for _, ssrc := range t.order {
		s := t.streams[ssrc]
		out += fmt.Sprintf("stream=%s ssrc=%08x rate=%d ", s.spec.Kind, ssrc, s.spec.Rate)
	}
	return out
}
