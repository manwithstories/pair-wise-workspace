// Package report assembles the delivery manifest: the auditable record of
// sources, timeline, frames, statistics and bitrate deviation.
package report

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/pipeline"
	"pairflow/internal/render"
	"pairflow/internal/timeline"
)

// Version is the manifest schema version.
const Version = 1

// Source is one input file's identity at delivery time.
type Source struct {
	Name     string `json:"name"`
	Track    string `json:"track"`
	Priority int    `json:"priority"`
	SHA256   string `json:"sha256"`
	Bytes    int    `json:"bytes"`
	Cues     int    `json:"cues"`
	Cached   bool   `json:"cache_hit"`
}

// Frame is one delivered frame's identity.
type Frame struct {
	Index       int    `json:"index"`
	FrameNumber int64  `json:"frame_number"`
	PTS         int64  `json:"pts_ticks"`
	SHA256      string `json:"sha256"`
	Bytes       int    `json:"bytes"`
	ActiveCues  int    `json:"active_cues"`
	Empty       bool   `json:"empty"`
	ClipPixels  int    `json:"clip_pixels"`
	Changed     int    `json:"changed_pixels"`
}

// Manifest is the complete delivery record.
type Manifest struct {
	Version       int       `json:"version"`
	CreatedBy     string    `json:"created_by"`
	FPS           string    `json:"fps"`
	TickRate      int64     `json:"tick_rate"`
	TimelineTicks int64     `json:"timeline_duration_ticks"`
	Chunk         int       `json:"chunk_frames"`
	Sources       []Source  `json:"sources"`
	Tracks        []string  `json:"tracks"`
	Frames        []Frame   `json:"frames"`
	Stats         Stats     `json:"stats"`
	Bitrate       Bitrate   `json:"bitrate"`
	Alignment     Alignment `json:"alignment"`
	CueCount      int       `json:"cues"`
	Truncated     int       `json:"truncated_cues"`
	PeakBuffer    int       `json:"peak_buffer_bytes"`
	Payload       Payload   `json:"payload"`
	Path          string    `json:"-"`
}

// Payload names the delivered artifacts.
type Payload struct {
	VTT          string `json:"vtt"`
	VTTBytes     int    `json:"vtt_bytes"`
	VTTSHA256    string `json:"vtt_sha256"`
	FramesDir    string `json:"frames_dir"`
	ManifestPath string `json:"manifest_path"`
}

// BuildInput gathers everything the manifest needs.
type BuildInput struct {
	Rate          clock.FrameRate
	FrameTicks    int64
	TimelineTicks int64
	Chunk         int
	Sources       []Source
	Tracks        []timeline.Track
	Frames        []pipeline.FrameDigest
	VTT           []byte
	VTTSkew       int64
	VTTCues       int
	VTTCueFirst   int64
	VTTCueLastEnd int64
	Truncated     int
	TargetBPS     int64
	FramesDir     string
	ManifestPath  string
	VTTName       string
	PeakBuffer    int
	ClockSkew     int64
}

// Build assembles and validates a manifest. Every frame must sit on the
// exact frame grid; the manifest skew is the residual tick error between
// the cue-derived span and the frame-derived span and must be reported,
// not hidden.
func Build(in BuildInput) (*Manifest, []error) {
	var errs []error
	m := &Manifest{
		Version:       Version,
		CreatedBy:     "pairflow/audit",
		FPS:           in.Rate.String(),
		TickRate:      clock.TickRate,
		TimelineTicks: in.TimelineTicks,
		Chunk:         in.Chunk,
		Sources:       in.Sources,
		Tracks:        trackNames(in.Tracks),
		CueCount:      in.VTTCues,
		Truncated:     in.Truncated,
		PeakBuffer:    in.PeakBuffer,
	}
	if in.FrameTicks <= 0 {
		errs = append(errs, fault.New(fault.StageManifest, "E_MANIFEST_RATE", "<manifest>", 0, "",
			"frame duration must be positive"))
		return nil, errs
	}
	for i, d := range in.Frames {
		if d.Index != i {
			errs = append(errs, fault.New(fault.StageManifest, "E_MANIFEST_INDEX", in.ManifestPath,
				d.PTS, "", "frame slot %d carries index %d", i, d.Index))
		}
		if d.PTS%in.FrameTicks != 0 {
			errs = append(errs, fault.New(fault.StageManifest, "E_MANIFEST_GRID", in.ManifestPath,
				d.PTS, "", "frame %d PTS is off the %s grid", d.Index, in.Rate))
		}
		expected := int64(i) * in.FrameTicks
		if d.PTS != expected {
			errs = append(errs, fault.New(fault.StageManifest, "E_MANIFEST_ORDER", in.ManifestPath,
				d.PTS, "", "frame %d PTS %d, want %d", d.Index, d.PTS, expected))
		}
		m.Frames = append(m.Frames, Frame{
			Index: d.Index, FrameNumber: d.FrameNumber, PTS: d.PTS, SHA256: d.SHA256,
			Bytes: d.Bytes, ActiveCues: d.ActiveCues, Empty: d.Empty,
			ClipPixels: d.ClipPixels, Changed: d.Changed,
		})
	}
	sort.SliceStable(m.Frames, func(i, j int) bool { return m.Frames[i].Index < m.Frames[j].Index })
	m.Stats = summarize(m.Frames)
	m.Bitrate = computeBitrate(in.TargetBPS, m.Stats.FrameBytes, in.TimelineTicks)
	m.Alignment = Alignment{
		FrameGridOK:       true,
		ManifestSkewTicks: in.ClockSkew,
		CueSkewTicks:      in.VTTSkew,
		FirstPTS:          firstPTS(m.Frames),
		LastPTS:           lastPTS(m.Frames),
		CueFirstTick:      in.VTTCueFirst,
		CueLastEndTick:    in.VTTCueLastEnd,
	}
	m.Payload = Payload{
		VTT:          in.VTTName,
		VTTBytes:     len(in.VTT),
		VTTSHA256:    render.Sum(in.VTT),
		FramesDir:    in.FramesDir,
		ManifestPath: in.ManifestPath,
	}
	// Payload totals must agree with the frame list.
	var declared int64
	for _, f := range m.Frames {
		declared += int64(f.Bytes)
	}
	if declared != m.Stats.FrameBytes {
		errs = append(errs, fault.New(fault.StageManifest, "E_MANIFEST_BYTES", in.ManifestPath,
			0, "", "frame bytes %d disagree with stats %d", declared, m.Stats.FrameBytes))
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return m, nil
}

// computeBitrate derives the exact delivered rate in bits per second,
// rounded half-up to an integer, then the signed percentage deviation.
// This is the only place floating point appears in delivery math; the
// acceptance gate compares the exact byte and tick totals instead.
// Write saves the manifest atomically and stamps its own path.
func Write(m *Manifest, path string) error {
	m.Path = path
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fault.New(fault.StageManifest, "E_MANIFEST_ENCODE", path, 0, "",
			"encode manifest: %v", err)
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fault.New(fault.StageManifest, "E_MANIFEST_DIR", path, 0, "",
			"create manifest directory: %v", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return fault.New(fault.StageManifest, "E_MANIFEST_WRITE", path, 0, "",
			"write temp: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fault.New(fault.StageManifest, "E_MANIFEST_RENAME", path, 0, "",
			"rename temp: %v", err)
	}
	return nil
}

// Load reads a manifest and verifies its schema version.
func Load(path string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.New(fault.StageManifest, "E_MANIFEST_READ", path, 0, "",
			"read manifest: %v", err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fault.New(fault.StageManifest, "E_MANIFEST_DECODE", path, 0, "",
			"decode manifest: %v", err)
	}
	if m.Version != Version {
		return nil, fault.New(fault.StageManifest, "E_MANIFEST_VERSION", path, 0, "",
			"manifest version %d, want %d", m.Version, Version)
	}
	m.Path = path
	return &m, nil
}

// Compare proves a resumed run matches a reference manifest frame-for-frame
// and shares bitrate, statistics and cue identity.
func Compare(a, b *Manifest) error {
	if a.Version != b.Version || a.FPS != b.FPS || a.TickRate != b.TickRate {
		return fsErr("E_COMPARE_SCHEMA", "schema differs: fps %s/%s tick %d/%d",
			a.FPS, b.FPS, a.TickRate, b.TickRate)
	}
	if len(a.Frames) != len(b.Frames) {
		return fsErr("E_COMPARE_FRAMES", "frame count %d != %d", len(a.Frames), len(b.Frames))
	}
	for i := range a.Frames {
		if a.Frames[i].SHA256 != b.Frames[i].SHA256 {
			return fsErr("E_COMPARE_HASH", "frame %d hash differs", i)
		}
		if a.Frames[i].PTS != b.Frames[i].PTS {
			return fsErr("E_COMPARE_PTS", "frame %d PTS differs", i)
		}
	}
	if a.CueCount != b.CueCount || a.Payload.VTTSHA256 != b.Payload.VTTSHA256 {
		return fsErr("E_COMPARE_VTT", "cue payload differs")
	}
	if a.Stats.FrameBytes != b.Stats.FrameBytes || a.Stats.ChangedPixels != b.Stats.ChangedPixels {
		return fsErr("E_COMPARE_STATS", "byte/statistics totals differ")
	}
	return nil
}

func fsErr(code, format string, args ...any) error {
	return fault.New(fault.StageManifest, code, "<compare>", 0, "", format, args...)
}

// Describe renders a one-line delivery summary for the terminal demo.
func (m *Manifest) Describe() string {
	return fmt.Sprintf("frames=%d cues=%d target_bps=%d actual_bps=%d delta_pct=%.2f",
		m.Stats.Frames, m.CueCount, m.Bitrate.TargetBPS, m.Bitrate.ActualBPS, m.Bitrate.DeltaPct)
}
