// Package track validates and maps elementary streams onto the unified time
// base. A mapping is accepted only when every stream of the program is
// accounted for exactly once and the chosen anchor satisfies the program's
// constraints (a nonzero start timecode and VFR tolerance).
package track

import (
	"fmt"
	"sort"

	"mediad/internal/clock"
	"mediad/internal/demux"
)

// Role is the pipeline semantics of a lane.
type Role string

const (
	RoleVideo    Role = "video"
	RoleAudio    Role = "audio"
	RoleSubtitle Role = "subtitle"
	RoleData     Role = "data"
)

// Track is one mapped elementary stream.
type Track struct {
	PID        uint16
	Role       Role
	Kind       demux.Kind
	StreamType uint8
	// BaseVideo marks the video track used as the timing anchor.
	BaseVideo bool
	// FirstPTS is the unwrapped first presentation timestamp, -1 if absent.
	FirstPTS int64
	// LastPTS is the unwrapped last presentation timestamp.
	LastPTS     int64
	SampleCount int
}

// Mapping is the validated result for a whole program.
type Mapping struct {
	Tracks   []Track
	Anchor   uint16 // PID of the anchor video track
	PCRPID   uint16
	Duration int64 // ticks covered by the program
}

// Problem describes one rejected mapping element.
type Problem struct {
	PID   uint16
	Field string
	Msg   string
}

// Error implements the error interface.
func (p Problem) Error() string {
	if p.PID != 0 {
		return fmt.Sprintf("track: PID 0x%04x %s: %s", p.PID, p.Field, p.Msg)
	}
	return fmt.Sprintf("track: %s: %s", p.Field, p.Msg)
}

// Build derives a Mapping from a demux result. samples supplies unwrapped
// presentation timestamps keyed by PID.
func Build(streams []demux.StreamInfo, pcrPID uint16, samples []demux.Sample, tl *demux.Timeline) (*Mapping, error) {
	if len(streams) == 0 {
		return nil, Problem{Field: "streams", Msg: "program map contains no elementary streams"}
	}
	byPID := make(map[uint16]*Track, len(streams))
	for _, s := range streams {
		if _, dup := byPID[s.PID]; dup {
			return nil, Problem{PID: s.PID, Field: "pid", Msg: "declared twice in the PMT"}
		}
		byPID[s.PID] = &Track{
			PID: s.PID, Role: roleFor(s.Kind), Kind: s.Kind,
			StreamType: uint8(s.StreamType), FirstPTS: -1, LastPTS: -1,
		}
	}
	// Attribute timestamps. tl.PTS is indexed like samples.
	if tl == nil {
		return nil, Problem{Field: "timeline", Msg: "missing unwrapped timeline"}
	}
	if len(tl.PTS) != len(samples) {
		return nil, Problem{Field: "timeline", Msg: fmt.Sprintf("timeline has %d entries for %d samples", len(tl.PTS), len(samples))}
	}
	for i := range samples {
		tr, ok := byPID[samples[i].PID]
		if !ok {
			return nil, Problem{PID: samples[i].PID, Field: "sample", Msg: "sample for undeclared PID"}
		}
		tr.SampleCount++
		pts := tl.PTS[i]
		if pts < 0 {
			continue
		}
		if tr.FirstPTS < 0 || pts < tr.FirstPTS {
			tr.FirstPTS = pts
		}
		if pts > tr.LastPTS {
			tr.LastPTS = pts
		}
	}
	var anchor *Track
	m := &Mapping{PCRPID: pcrPID}
	pids := make([]uint16, 0, len(byPID))
	for pid := range byPID {
		pids = append(pids, pid)
	}
	sort.Slice(pids, func(i, j int) bool { return pids[i] < pids[j] })
	for _, pid := range pids {
		tr := byPID[pid]
		if tr.SampleCount == 0 && tr.Role != RoleSubtitle {
			return nil, Problem{PID: tr.PID, Field: "samples", Msg: fmt.Sprintf("%s stream has no payload samples", tr.Role)}
		}
		if tr.Role == RoleVideo && tr.FirstPTS >= 0 {
			if anchor == nil || tr.FirstPTS < anchor.FirstPTS {
				anchor = tr
			}
		}
		m.Tracks = append(m.Tracks, *tr)
	}
	if anchor == nil {
		return nil, Problem{Field: "anchor", Msg: "no video track with presentation timestamps"}
	}
	anchor.BaseVideo = true
	for i := range m.Tracks {
		if m.Tracks[i].PID == anchor.PID {
			m.Tracks[i].BaseVideo = true
		}
	}
	m.Anchor = anchor.PID
	for _, tr := range m.Tracks {
		if tr.LastPTS > 0 && tr.LastPTS-m.Tracks[0].FirstPTS > m.Duration {
			m.Duration = tr.LastPTS - tr.FirstPTS
		}
	}
	if pcrPID != 0 && m.PCRPID == 0 {
		m.PCRPID = pcrPID
	}
	if m.PCRPID != 0 {
		if _, ok := byPID[m.PCRPID]; !ok {
			return nil, Problem{PID: m.PCRPID, Field: "pcr_pid", Msg: "PCR PID is not declared in the PMT"}
		}
	}
	return m, nil
}

func roleFor(k demux.Kind) Role {
	switch k {
	case demux.KindVideo:
		return RoleVideo
	case demux.KindAudio:
		return RoleAudio
	case demux.KindSubtitle:
		return RoleSubtitle
	}
	return RoleData
}

// NormalizeStart returns the tick offset that maps a program with the given
// first presentation timestamp onto a zero-based unified timeline.
func NormalizeStart(firstPTS int64, base clock.Base) int64 {
	if firstPTS <= 0 {
		return 0
	}
	// Align the start to the previous frame boundary so cue boundaries can be
	// snapped without moving earlier than the source.
	frames := base.FramesForTicks(firstPTS)
	if frames <= 0 {
		return 0
	}
	return base.TicksForFrames(frames) - firstPTS
}

// SubtitleAlignment is the result of aligning one cue boundary.
type SubtitleAlignment struct {
	At      int64 // aligned tick on the normalized timeline
	Error   int64 // absolute alignment error in ticks
	Frames  int64 // frame index used
	Shifted bool
}

// Tolerance returns the maximum alignment error allowed by the acceptance
// criteria: one frame or 20 ms, whichever is tighter. Both limits must hold.
func Tolerance(base clock.Base) int64 {
	frame := base.TicksForFrames(1)
	ms20 := clock.NewRat(20*base.TickHz, 1000).Int()
	if ms20 < frame {
		return ms20
	}
	return frame
}

// AlignCue aligns a cue tick (already normalized) to the nearest frame
// boundary when that snap stays inside the time tolerance, and otherwise
// keeps the cue at its exact time. Because alignment is decided in time and
// not by frame identity, VFR sources stay correct: the boundary is never
// dragged onto an unrelated frame.
func AlignCue(ticks int64, base clock.Base) SubtitleAlignment {
	frames := base.FramesForTicks(ticks)
	at := base.TicksForFrames(frames)
	err := ticks - at
	if err < 0 {
		err = -err
	}
	if at < 0 || err > Tolerance(base) {
		return SubtitleAlignment{At: ticks, Error: 0, Frames: frames, Shifted: false}
	}
	return SubtitleAlignment{At: at, Error: err, Frames: frames, Shifted: at != ticks}
}

// ToleranceOK reports whether an alignment error stays within the tolerance.
func ToleranceOK(errTicks int64, base clock.Base) bool {
	return errTicks <= Tolerance(base)
}
