package fixture

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// Generate synthesises the base MXF/MP4 assets and derives the fault
// samples into dir. Everything is deterministic for a given seed; no
// external files are referenced.
func Generate(dir string, seed int64) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Fault parameters derived from the seed (deterministic per seed).
	wrapBase := uint64(1<<32) - (15000 + uint64(seed%997)) // 32-bit counter start
	driftPct := 2 + seed%5                                 // drift jump in percent
	truncRatio := 0.55 + float64(seed%20)/100.0            // truncated box ratio

	j := func(name string) string { return filepath.Join(dir, name) }

	// 1. Clean masters.
	if err := ff("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=25:duration=3",
		"-f", "lavfi", "-i", "sine=frequency=330:sample_rate=48000:duration=3",
		"-c:v", "mpeg2video", "-g", "12", "-bf", "2",
		"-c:a", "pcm_s16le", j("normal.mxf")); err != nil {
		return err
	}
	if err := ff("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=3",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=3",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30", "-bf", "2",
		"-pix_fmt", "yuv420p", "-c:a", "aac", j("normal.mp4")); err != nil {
		return err
	}

	// 2. VFR with B-frame reorder: drop a deterministic frame pattern.
	if err := ff("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=4",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=4",
		"-vf", "select='not(eq(mod(n,7),3))'", "-fps_mode", "vfr",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30", "-bf", "2",
		"-pix_fmt", "yuv420p", "-c:a", "aac", j("vfr.mp4")); err != nil {
		return err
	}

	// 3. Drift jump: nominal clock up to 1.5 s, then a sudden rate change.
	// NB: this ffmpeg build's expression parser drops decimal-point
	// literals, so all constants are integer ratios; settb and
	// -enc_time_base keep sub-frame timestamp resolution end to end.
	drift := fmt.Sprintf("settb=1/90000,setpts='if(lt(N,45),PTS,(PTS-3/2)*(100+%d)/100+3/2)'", driftPct)
	if err := ff("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=4",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=4",
		"-vf", drift, "-fps_mode", "passthrough", "-enc_time_base", "1/90000",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30", "-bf", "2",
		"-pix_fmt", "yuv420p", "-c:a", "aac", j("drift.mp4")); err != nil {
		return err
	}

	// 4. Wrap + ambiguity: fragmented MP4 whose tfdt values are patched
	// to emulate a wrapping 32-bit clock; one fragment gets a jump of
	// half the modulus, which is unresolvable and must be quarantined.
	if err := ff("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=5",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=5",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "15", "-bf", "2",
		"-pix_fmt", "yuv420p", "-c:a", "aac",
		"-movflags", "frag_keyframe+empty_moov+default_base_moof",
		j("wrap.mp4")); err != nil {
		return err
	}
	const frags = 10 // 5 s at g=15 (0.5 s fragments)
	if err := patchTfdt(j("wrap.mp4"), func(moof int, old uint64) uint64 {
		if moof >= frags {
			return old
		}
		v := (old + wrapBase) % (1 << 32)
		if moof >= 6 { // half-modulus jump: ambiguous cycle
			v = (v + (1 << 31)) % (1 << 32)
		}
		return v
	}); err != nil {
		return err
	}

	// 5. Metadata conflicts: rotate tag vs display matrix, colour tag vs
	// codec parameters, clean aperture vs coded size.
	if err := ff("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=3",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=3",
		"-vf", "setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30", "-bf", "2",
		"-pix_fmt", "yuv420p",
		"-c:a", "aac", "-movflags", "use_metadata_tags",
		"-metadata", "rotate=45", "-metadata", "color_primaries=bt2020",
		j("meta.mp4")); err != nil {
		return err
	}
	if err := patchTkhdRotation(j("meta.mp4")); err != nil {
		return err
	}
	if err := insertClap(j("meta.mp4"), 320, 200); err != nil {
		return err
	}

	// 6. Truncated box: faststart copy cut mid-mdat, so the container
	// structure violation and the demux failure both surface.
	if err := ff("-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=3",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=3",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30", "-bf", "2",
		"-pix_fmt", "yuv420p", "-c:a", "aac", "-movflags", "+faststart",
		j("truncated.mp4")); err != nil {
		return err
	}
	if err := truncateFile(j("truncated.mp4"), truncRatio); err != nil {
		return err
	}
	return nil
}

// ff runs the local ffmpeg CLI with deterministic, quiet settings.
func ff(args ...string) error {
	full := append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)
	cmd := exec.Command("ffmpeg", full...)
	cmd.Env = append(os.Environ(), "AV_LOG_FORCE_NOCOLOR=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg %v: %w: %s", args[len(args)-1], err, out)
	}
	return nil
}
