package report

import (
	"math"
	"sort"

	"pairflow/internal/clock"
	"pairflow/internal/render"
	"pairflow/internal/timeline"
)

// Bitrate records target versus delivered rate.
type Bitrate struct {
	TargetBPS     int64   `json:"target_bps"`
	ActualBPS     int64   `json:"actual_bps"`
	DeltaPct      float64 `json:"delta_pct"`
	TotalBytes    int64   `json:"total_bytes"`
	DurationTicks int64   `json:"duration_ticks"`
	TickRate      int64   `json:"tick_rate"`
}

// Stats is the pixel and coverage summary.
type Stats struct {
	Frames        int    `json:"frames"`
	EmptyFrames   int    `json:"empty_frames"`
	WithCues      int    `json:"frames_with_cues"`
	ClippedFrames int    `json:"clipped_frames"`
	Clipped       int    `json:"clipped"`
	ChangedPixels int64  `json:"changed_pixels"`
	FrameBytes    int64  `json:"frame_bytes"`
	UniqueImages  int    `json:"unique_images"`
	FirstFrameSHA string `json:"first_frame_sha256"`
	LastFrameSHA  string `json:"last_frame_sha256"`
}

// Alignment proves the outputs agree with the shared tick grid.
type Alignment struct {
	FrameGridOK       bool  `json:"frame_grid_aligned"`
	ManifestSkewTicks int64 `json:"manifest_skew_ticks"`
	CueSkewTicks      int64 `json:"cue_skew_ticks"`
	FirstPTS          int64 `json:"first_pts_ticks"`
	LastPTS           int64 `json:"last_pts_ticks"`
	CueFirstTick      int64 `json:"cue_first_ticks"`
	CueLastEndTick    int64 `json:"cue_last_end_ticks"`
}

func computeBitrate(target int64, totalBytes, durationTicks int64) Bitrate {
	b := Bitrate{
		TargetBPS: target, TotalBytes: totalBytes,
		DurationTicks: durationTicks, TickRate: clock.TickRate,
	}
	bps, _ := render.Bitrate(totalBytes, durationTicks)
	b.ActualBPS = int64(bps + 0.5)
	if target > 0 {
		b.DeltaPct = math.Round(float64(b.ActualBPS-target)/float64(target)*10000) / 100
	}
	return b
}

func summarize(frames []Frame) Stats {
	s := Stats{Frames: len(frames)}
	for _, f := range frames {
		if f.Empty {
			s.EmptyFrames++
		} else {
			s.WithCues++
		}
		if f.ClipPixels > 0 {
			s.ClippedFrames++
			s.Clipped += f.ClipPixels
		}
		s.ChangedPixels += int64(f.Changed)
		s.FrameBytes += int64(f.Bytes)
	}
	if len(frames) > 0 {
		s.FirstFrameSHA = frames[0].SHA256
		s.LastFrameSHA = frames[len(frames)-1].SHA256
	}
	s.UniqueImages = countUnique(frames)
	return s
}

func countUnique(frames []Frame) int {
	seen := make(map[string]struct{}, len(frames))
	for _, f := range frames {
		seen[f.SHA256] = struct{}{}
	}
	return len(seen)
}

func firstPTS(f []Frame) int64 {
	if len(f) == 0 {
		return 0
	}
	return f[0].PTS
}

func lastPTS(f []Frame) int64 {
	if len(f) == 0 {
		return 0
	}
	return f[len(f)-1].PTS
}

func trackNames(tracks []timeline.Track) []string {
	out := make([]string, len(tracks))
	for i, t := range tracks {
		out[i] = t.Name
	}
	sort.SliceStable(out, func(i, j int) bool {
		if tracks[i].Priority != tracks[j].Priority {
			return tracks[i].Priority < tracks[j].Priority
		}
		return out[i] < out[j]
	})
	return out
}
