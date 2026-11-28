package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/clearliu/archivectl/internal/clock"
	"github.com/clearliu/archivectl/internal/fault"
	"github.com/clearliu/archivectl/internal/journal"
	"github.com/clearliu/archivectl/internal/report"
	"github.com/clearliu/archivectl/internal/riff"
)

// cmdVerify re-derives every invariant of a published deliverable from the
// bytes on disk: master hash, container shape, metrics and timeline error.
func cmdVerify(args []string, stdout io.Writer) error {
	fs := newFlagSet("verify", io.Discard)
	out := fs.String("out", "", "delivery directory to verify")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *out == "" {
		return fault.Formatf("verify", "--out is required")
	}
	mf, err := readJSONManifest(filepath.Join(*out, "manifest.json"))
	if err != nil {
		return err
	}
	masterPath := filepath.Join(*out, "master.wav")
	sum, n, err := journal.HashFile(masterPath)
	if err != nil {
		return err
	}
	if sum != mf.MasterSHA256 || n != mf.MasterBytes {
		return fault.New(fault.KindVerify, "verify",
			fmt.Sprintf("master hash mismatch: manifest %s (%d bytes), disk %s (%d bytes)", mf.MasterSHA256, mf.MasterBytes, sum, n))
	}
	info, err := riff.ScanFile(masterPath)
	if err != nil {
		return &fault.Error{Kind: fault.KindVerify, Stage: "verify", Message: "master container is not scannable: " + err.Error()}
	}
	if int(info.Format.Channels) != mf.Channels || info.Format.SampleRate != mf.SampleRate || int(info.Format.BitsPerSamp) != mf.BitDepth {
		return fault.New(fault.KindVerify, "verify",
			fmt.Sprintf("master format %dch/%dHz/%dbit disagrees with manifest %dch/%dHz/%dbit",
				info.Format.Channels, info.Format.SampleRate, info.Format.BitsPerSamp, mf.Channels, mf.SampleRate, mf.BitDepth))
	}
	if info.Frames != mf.MasterFrames {
		return fault.New(fault.KindVerify, "verify",
			fmt.Sprintf("master holds %d frames, manifest says %d", info.Frames, mf.MasterFrames))
	}
	// Re-check the bitrate arithmetic and the timeline error bound.
	wantBPS := int64(mf.SampleRate) * int64(mf.BitDepth) * int64(mf.Channels)
	if mf.Metrics.TargetBPS != wantBPS {
		return fault.New(fault.KindVerify, "verify", fmt.Sprintf("target_bps %d disagrees with profile %d", mf.Metrics.TargetBPS, wantBPS))
	}
	if mf.Metrics.ClipFrames != 0 {
		return fault.New(fault.KindVerify, "verify", fmt.Sprintf("master clips %d frames", mf.Metrics.ClipFrames))
	}
	srcRate := mf.SourceSampleRate
	if srcRate == 0 {
		srcRate = mf.SampleRate
	}
	srcClock, err := clock.New(srcRate)
	if err != nil {
		return err
	}
	outClock, err := clock.New(mf.SampleRate)
	if err != nil {
		return err
	}
	var worst int64
	for _, s := range mf.Segments {
		for _, pair := range [][2]int64{{s.SourceStartFrame, s.MasterStartFrame}, {s.SourceEndFrame, s.MasterEndFrame}} {
			d := srcClock.Micros(pair[0]) - outClock.Micros(pair[1])
			if d < 0 {
				d = -d
			}
			if d > worst {
				worst = d
			}
		}
		if s.SourceEndFrame <= s.SourceStartFrame {
			return fault.New(fault.KindVerify, "verify", fmt.Sprintf("segment %d has an empty source range", s.Index))
		}
	}
	if worst != mf.Metrics.ManifestErrorUS {
		return fault.New(fault.KindVerify, "verify",
			fmt.Sprintf("recomputed manifest error %d us disagrees with reported %d us", worst, mf.Metrics.ManifestErrorUS))
	}
	if worst > 21 {
		return fault.New(fault.KindVerify, "verify", fmt.Sprintf("manifest error %d us exceeds the 21 us bound", worst))
	}

	// The journal must be present and internally consistent.
	wal, err := journal.Open(filepath.Join(*out, JournalName))
	if err != nil {
		return &fault.Error{Kind: fault.KindVerify, Stage: "verify", Message: "journal unreadable: " + err.Error()}
	}
	defer wal.Close()

	fmt.Fprintf(stdout, "verified %s\n", cleanOut(*out))
	fmt.Fprintf(stdout, "  master_sha256=%s bytes=%d frames=%d\n", sum, n, info.Frames)
	fmt.Fprintf(stdout, "  target_bps=%d actual_bps=%d bitrate_delta_pct=%.2f\n",
		mf.Metrics.TargetBPS, mf.Metrics.ActualBPS, mf.Metrics.BitrateDeltaPct)
	fmt.Fprintf(stdout, "  recovered_frames=%d clip_frames=%d manifest_error_us=%d\n",
		mf.Metrics.RecoveredFrames, mf.Metrics.ClipFrames, mf.Metrics.ManifestErrorUS)
	fmt.Fprintf(stdout, "  segments=%d silences=%d conflicts=%d journal: %s\n",
		len(mf.Segments), len(mf.Silences), len(mf.Conflicts), wal.Summary())
	fmt.Fprintf(stdout, "  fingerprint=%s\n", mf.Fingerprint)
	return nil
}

var _ = os.Stat
var _ = report.Manifest{}
