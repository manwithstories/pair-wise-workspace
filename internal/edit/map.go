// Package edit maps the manifest edit list onto a gapless master-sample
// timeline. Empty edits and missing-audio bindings become explicit silence
// slots; every interval length is rounded to the nearest 48 kHz sample so
// the realized output never differs from the edit mapping by more than one
// output sample per segment.
package edit

import (
	"fmt"

	"mediad/internal/clock"
	"mediad/internal/fault"
	"mediad/internal/manifest"
)

// SourceInfo is the probe-derived subset the planner needs per source.
type SourceInfo struct {
	AbsPath        string
	AudioMPXIndex  int
	HasAudio       bool
	Channels       int
	SampleRate     int
	Timebase       [2]int64
	StartPts       int64
	BindingOptional bool
}

// MappedEdit is one resolved timeline slot.
type MappedEdit struct {
	EditID       string
	SourceID     string
	StreamID     string
	AbsPath      string
	AudioIndex   int
	Empty        bool // empty edit: timeline silence with no source
	MissingAudio bool // source exists but declares no usable audio
	Optional     bool
	// Source interval in source timebase ticks.
	SrcStartPts int64
	SrcDuration int64
	Timebase    clock.Rational
	SrcRate     int
	SrcChannels int
	// Output interval in master 48 kHz samples.
	OutStart  int64
	OutLength int64
}

// TotalSamples is the realized output length.
func (m MappedEdit) TotalSamples() int64 { return m.OutStart + m.OutLength }

// Plan resolves every edit against probe source information.
func Plan(m *manifest.Manifest, infos map[string]SourceInfo) ([]MappedEdit, error) {
	out := make([]MappedEdit, 0, len(m.Edits))
	var cursor int64
	for _, e := range m.Edits {
		me := MappedEdit{EditID: e.ID, SourceID: e.SourceID, StreamID: e.StreamID,
			SrcStartPts: e.StartPts, SrcDuration: e.Duration, OutStart: cursor}
		if e.SourceID == "" {
			// Empty edit: duration ticks are master samples directly.
			me.Empty = true
			me.OutLength = e.Duration
			cursor, _ = clock.Add(cursor, me.OutLength)
			out = append(out, me)
			continue
		}
		info, ok := infos[e.SourceID]
		if !ok {
			return nil, fault.New(fault.KindIllegalTimestamp, fault.PhaseEdit,
				"edit "+e.ID+" has no probed source: "+e.SourceID)
		}
		tb, err := clock.New(info.Timebase[0], info.Timebase[1])
		if err != nil {
			return nil, fault.New(fault.KindIllegalTimestamp, fault.PhaseEdit,
				"edit "+e.ID+": "+err.Error())
		}
		me.Timebase = tb
		me.SrcRate = info.SampleRate
		me.SrcChannels = info.Channels
		me.AbsPath = info.AbsPath
		me.AudioIndex = info.AudioMPXIndex
		me.Optional = info.BindingOptional
		me.MissingAudio = !info.HasAudio
		length, err := tb.ToSamples(e.Duration)
		if err != nil {
			return nil, fault.New(fault.KindIllegalTimestamp, fault.PhaseEdit,
				fmt.Sprintf("edit %s duration overflows master clock", e.ID))
		}
		me.OutLength = length
		cursor, err = clock.Add(cursor, length)
		if err != nil {
			return nil, fault.New(fault.KindIllegalTimestamp, fault.PhaseEdit,
				"timeline length overflow at edit "+e.ID)
		}
		out = append(out, me)
	}
	return out, nil
}

// TotalOutputSamples sums the planned slots.
func TotalOutputSamples(edits []MappedEdit) int64 {
	if len(edits) == 0 {
		return 0
	}
	last := edits[len(edits)-1]
	return last.OutStart + last.OutLength
}
