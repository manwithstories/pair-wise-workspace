package main

import (
	"fmt"
	"io"
	"os"

	"github.com/clearliu/archivectl/internal/commit"
	"github.com/clearliu/archivectl/internal/fault"
	"github.com/clearliu/archivectl/internal/report"
)

func cmdResume(args []string, stdout io.Writer) error {
	fs := newFlagSet("resume", io.Discard)
	out := fs.String("out", "", "delivery directory to finish")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *out == "" {
		return fault.Formatf("resume", "--out is required")
	}
	stageDir := commit.StageDir(*out)
	if _, err := os.Stat(stageDir); err != nil {
		return fault.New(fault.KindConflict, "resume",
			fmt.Sprintf("no interrupted deliverable staged at %s (nothing to resume)", stageDir))
	}
	rc, err := commit.ReadReceipt(*out)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "resume: found staged deliverable with %d artifacts (journal seq last)\n", len(rc.Files))
	// PublishStaged re-verifies every staged artifact against the receipt and
	// promotes atomically; bytes are never rewritten, so the replay produces
	// the same master hash as the interrupted run.
	if err := commit.PublishStaged(*out); err != nil {
		return err
	}
	mf, err := readJSONManifest(*out + "/manifest.json")
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "resume: published %s\n", cleanOut(*out))
	fmt.Fprintf(stdout, "  target_bps=%d actual_bps=%d bitrate_delta_pct=%.2f\n",
		mf.Metrics.TargetBPS, mf.Metrics.ActualBPS, mf.Metrics.BitrateDeltaPct)
	fmt.Fprintf(stdout, "  recovered_frames=%d clip_frames=%d manifest_error_us=%d\n",
		mf.Metrics.RecoveredFrames, mf.Metrics.ClipFrames, mf.Metrics.ManifestErrorUS)
	fmt.Fprintf(stdout, "  master_sha256=%s\n", mf.MasterSHA256)
	return nil
}

var _ = report.Manifest{}
