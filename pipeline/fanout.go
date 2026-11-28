// Package pipeline orchestrates the rendition fan-out and the shared-clock
// fan-in boundary check. It is deliberately free of networking: every
// rendition is produced by the local FFmpeg binary, damaged and recovered
// through the transport layer, then cross-validated against the others on
// the single nanosecond time base before manifests are written.
package pipeline

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"

	"github.com/clearliu/archivectl/clock"
)

// Rendition is one target bitrate representation of the recovered master.
type Rendition struct {
	Name       string
	Bandwidth  uint32 // bits per second, used in the master playlist
	Resolution string // e.g. "640x360"
	// FFmpeg video bitrate argument.
	VideoBitrate string
}

// DefaultRenditions returns the minimum three representations required by
// the archive contract, ordered low to high.
func DefaultRenditions() []Rendition {
	return []Rendition{
		{Name: "low", Bandwidth: 400_000, Resolution: "640x360", VideoBitrate: "300k"},
		{Name: "mid", Bandwidth: 1_200_000, Resolution: "1280x720", VideoBitrate: "1000k"},
		{Name: "high", Bandwidth: 3_000_000, Resolution: "1920x1080", VideoBitrate: "2600k"},
	}
}

// SegmentConfig fixes the geometry shared by every rendition so keyframe
// cuts land on the same clock instants.
type SegmentConfig struct {
	// SegmentSeconds is the HLS segment duration and FFmpeg GOP size.
	SegmentSeconds int
	// FrameRate is the constant output frame rate for every rendition.
	FrameRate int
	// BoundaryTolerance is the maximum allowed cross-rendition boundary
	// drift on the shared nanosecond clock.
	BoundaryTolerance clock.Nanosecond
}

// DefaultSegmentConfig targets 1-second segments at 30 fps with a 1 ms
// alignment budget, matching the acceptance metrics.
func DefaultSegmentConfig() SegmentConfig {
	return SegmentConfig{
		SegmentSeconds:    1,
		FrameRate:         30,
		BoundaryTolerance: clock.Nanosecond(clock.NanosecondsPerMillisecond),
	}
}

// Transcoder wraps the local FFmpeg binary. No remote capability is used;
// only absolute local input/output paths are ever passed.
type Transcoder struct {
	Bin string
}

// NewTranscoder locates ffmpeg on PATH (caller may override the binary).
func NewTranscoder() (*Transcoder, error) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, clock.NewFault(clock.FaultIO, -1, "pipeline",
			"ffmpeg not found on PATH: %v", err)
	}
	return &Transcoder{Bin: bin}, nil
}

// FanOut runs one FFmpeg per rendition with identical GOP/keyframe geometry
// so every cut is a keyframe and boundaries align across layers. Output is
// a single MPEG-TS stream at outPath.
func (tc *Transcoder) FanOut(ctx context.Context, src string, outPath string, r Rendition, cfg SegmentConfig) error {
	gop := cfg.SegmentSeconds * cfg.FrameRate
	// -g fixes the keyframe interval; -force_key_frames makes the first
	// frame of every segment an IDR even across scene changes. Bitexact
	// and fixed seed keep output deterministic for repeated runs.
	args := []string{
		"-y",
		"-hide_banner", "-loglevel", "error",
		"-i", src,
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-b:v", r.VideoBitrate,
		"-maxrate", r.VideoBitrate,
		"-bufsize", r.VideoBitrate,
		"-pix_fmt", "yuv420p",
		"-r", fmt.Sprintf("%d", cfg.FrameRate),
		"-g", fmt.Sprintf("%d", gop),
		"-keyint_min", fmt.Sprintf("%d", gop),
		"-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", cfg.SegmentSeconds),
		"-sc_threshold", "0",
		"-an",
		"-fflags", "+bitexact", "-flags:v", "+bitexact",
		"-f", "mpegts",
		outPath,
	}
	cmd := exec.CommandContext(ctx, tc.Bin, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return clock.NewFault(clock.FaultIO, -1, "pipeline",
			"ffmpeg fan-out %s failed: %v: %s", r.Name, err, trimOutput(out))
	}
	return nil
}

// Segment is one produced HLS media segment on disk.
type Segment struct {
	Index    int
	Path     string
	Duration clock.Nanosecond
}

// FanOutSegments runs FFmpeg's HLS muxer so the output is already split at
// every keyframe into fixed-duration segment files. All renditions share
// the same segment duration and GOP geometry, which is what lets the fan-in
// prove boundary alignment on the shared clock.
func (tc *Transcoder) FanOutSegments(ctx context.Context, src, dir, name string, r Rendition, cfg SegmentConfig) ([]Segment, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, clock.NewFault(clock.FaultIO, -1, "pipeline", "segment dir: %v", err)
	}
	pattern := filepath.Join(dir, name+"-%05d.ts")
	gop := cfg.SegmentSeconds * cfg.FrameRate
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-i", src,
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-b:v", r.VideoBitrate,
		"-maxrate", r.VideoBitrate,
		"-bufsize", r.VideoBitrate,
		"-pix_fmt", "yuv420p",
		"-r", fmt.Sprintf("%d", cfg.FrameRate),
		"-g", fmt.Sprintf("%d", gop),
		"-keyint_min", fmt.Sprintf("%d", gop),
		"-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", cfg.SegmentSeconds),
		"-sc_threshold", "0",
		"-an",
		"-fflags", "+bitexact", "-flags:v", "+bitexact",
		"-f", "hls",
		"-hls_time", fmt.Sprintf("%d", cfg.SegmentSeconds),
		"-hls_playlist_type", "vod",
		"-hls_list_size", "0",
		"-hls_segment_filename", pattern,
		filepath.Join(dir, name+".m3u8"),
	}
	cmd := exec.CommandContext(ctx, tc.Bin, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, clock.NewFault(clock.FaultIO, -1, "pipeline",
			"ffmpeg segment fan-out %s failed: %v: %s", name, err, trimOutput(out))
	}
	matches, err := filepath.Glob(filepath.Join(dir, name+"-*.ts"))
	if err != nil {
		return nil, clock.NewFault(clock.FaultIO, -1, "pipeline", "glob segments: %v", err)
	}
	sort.Strings(matches)
	dur := clock.Nanosecond(int64(cfg.SegmentSeconds) * clock.NanosecondsPerSecond)
	segs := make([]Segment, 0, len(matches))
	for i, m := range matches {
		segs = append(segs, Segment{Index: i, Path: m, Duration: dur})
	}
	return segs, nil
}

func trimOutput(b []byte) string {
	const max = 240
	if len(b) <= max {
		return string(b)
	}
	return string(b[:max]) + "..."
}
