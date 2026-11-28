// Package selftest runs the end-to-end archive recovery demonstration:
// it generates a local Matroska master, fans it out to multiple renditions,
// pushes every layer through independent seeded link damage and recovery,
// cross-validates boundaries on the shared clock and renders the HLS set.
// Everything is local and deterministic; no network or key material is used.
package selftest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/clearliu/archivectl/clock"
	"github.com/clearliu/archivectl/pipeline"
)

// Paths collects the on-disk layout for one run.
type Paths struct {
	Root      string
	Master    string
	Recovered string
	Damaged   string
	Success   string
}

// Layout builds the directory layout under root and returns the paths.
func Layout(root string) Paths {
	return Paths{
		Root:      root,
		Master:    filepath.Join(root, "master.webm"),
		Recovered: filepath.Join(root, "recovered"),
		Damaged:   filepath.Join(root, "damaged"),
		Success:   filepath.Join(root, "success"),
	}
}

func mkdir(p Paths) error {
	for _, d := range []string{p.Root, p.Recovered, p.Damaged, p.Success} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return clock.NewFault(clock.FaultIO, -1, "selftest", "mkdir %s: %v", d, err)
		}
	}
	return nil
}

// GenerateMaster synthesizes a deterministic short video with FFmpeg and
// muxes it into a Matroska/WebM container. Fixed testsrc, frame rate,
// duration and bitexact flags make repeated runs byte-identical on the
// same machine.
func GenerateMaster(ctx context.Context, tc *pipeline.Transcoder, cfg pipeline.SegmentConfig, out string, durationSec int) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return clock.NewFault(clock.FaultIO, -1, "selftest", "master dir: %v", err)
	}
	// testsrc2 gives a moving pattern; -g 1 forces every frame to be a
	// keyframe in the source so rendition cut alignment is unambiguous.
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i",
		fmt.Sprintf("testsrc2=size=1280x720:rate=%d:duration=%d", cfg.FrameRate, durationSec),
		"-c:v", "libvpx-vp9",
		"-b:v", "2M",
		"-g", "1",
		"-keyint_min", "1",
		"-an",
		"-fflags", "+bitexact",
		"-flags:v", "+bitexact",
		out,
	}
	cmd := exec.CommandContext(ctx, tc.Bin, args...)
	if b, err := cmd.CombinedOutput(); err != nil {
		return clock.NewFault(clock.FaultIO, -1, "selftest",
			"master generation failed: %v: %s", err, trim(b))
	}
	return nil
}

func trim(b []byte) string {
	const n = 200
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "..."
}

// exists reports whether a local path is present.
func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
