package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/pipeline"
	"pairflow/internal/report"
	"pairflow/internal/subtitle"
)

// runMain captures stdout/stderr and the exit code for an argv.
func runMain(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	rOut, wOut, _ := os.Pipe()
	rErr, wErr, _ := os.Pipe()
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = wOut, wErr
	code := runArgs(args)
	wOut.Close()
	wErr.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	var bufOut, bufErr bytes.Buffer
	io.Copy(&bufOut, rOut)
	io.Copy(&bufErr, rErr)
	return code, bufOut.String(), bufErr.String()
}

func TestDemoDeliversCompletePackage(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := runMain(t,
		"demo", "--out", dir, "--fps", "30000/1001",
		"--target-bps", "800000", "--chunk", "8", "--slow-consumer-ms", "0")
	if code != exitOK {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	for _, key := range []string{
		"frames=360", "cues=", "target_bps=800000", "actual_bps=", "delta_pct=",
		"clipped=", "changed_pixels=", "manifest_skew_ticks=0",
		"peak_buffer_bytes=", "frame_sha256=",
	} {
		if !strings.Contains(out, key) {
			t.Errorf("stdout missing %q:\n%s", key, out)
		}
	}
	m, err := report.Load(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Stats.Frames != 360 {
		t.Errorf("frames = %d, want 360 (12 s at 30000/1001)", m.Stats.Frames)
	}
	if m.Alignment.ManifestSkewTicks != 0 || !m.Alignment.FrameGridOK {
		t.Errorf("alignment = %+v", m.Alignment)
	}
	if m.Bitrate.TargetBPS != 800000 || m.Bitrate.DeltaPct == 0 {
		t.Errorf("bitrate = %+v", m.Bitrate)
	}
	if !strings.HasPrefix(m.Stats.FirstFrameSHA, "") || len(m.Stats.FirstFrameSHA) != 64 {
		t.Errorf("frame hash = %q", m.Stats.FirstFrameSHA)
	}
	// Package contents: VTT, PNG frames and manifest.
	if _, err := os.Stat(filepath.Join(dir, "track.vtt")); err != nil {
		t.Error(err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "frames"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 360 {
		t.Errorf("png frames on disk = %d", len(entries))
	}
}

func TestDemoInterruptThenResumeEqual(t *testing.T) {
	ref := t.TempDir()
	if code, _, e := runMain(t, "demo", "--out", ref, "--slow-consumer-ms", "0"); code != exitOK {
		t.Fatalf("reference demo: %d %s", code, e)
	}
	run := t.TempDir()
	code, _, e := runMain(t, "demo", "--out", run, "--slow-consumer-ms", "0", "--interrupt-after", "40")
	if code != exitInterrupted {
		t.Fatalf("interrupt exit = %d, want %d\n%s", code, exitInterrupted, e)
	}
	if !pipeline.Exists(filepath.Join(run, "checkpoint")) {
		t.Fatal("checkpoint not preserved after interrupt")
	}
	code, out, e := runMain(t, "demo", "--out", run, "--slow-consumer-ms", "0",
		"--resume", "--compare", filepath.Join(ref, "manifest.json"))
	if code != exitOK {
		t.Fatalf("resume exit = %d\n%s\n%s", code, out, e)
	}
	if !strings.Contains(out, "resume_equal=true") {
		t.Errorf("resume did not prove equality:\n%s", out)
	}
	if !strings.Contains(out, "resume_from=") {
		t.Errorf("resume did not report its prefix:\n%s", out)
	}
}

func TestDemoRejectsReversedSource(t *testing.T) {
	// Drive the parse stage directly with a reversed span; the CLI path is
	// covered separately, and this pins the fault code and offset.
	body := "1\n00:00:08,000 --> 00:00:03,000\nreversed\n"
	_, err := subtitle.Parse([]byte(body), subtitle.ParseOptions{
		Source: "eng.srt", Rate: clock.Rate25,
	})
	fe, ok := fault.As(err)
	if !ok || fe.Code != "E_SRT_TIME" || fe.Stage != fault.StageParse || fe.Offset != 2 {
		t.Fatalf("reversed cue fault = %+v", err)
	}
}

func TestDemoRejectsBadRate(t *testing.T) {
	code, _, errOut := runMain(t, "demo", "--out", t.TempDir(), "--fps", "29.97")
	if code != exitInputError {
		t.Errorf("exit = %d, want %d", code, exitInputError)
	}
	if !strings.Contains(errOut, "29.97") {
		t.Errorf("stderr = %q", errOut)
	}
}

func TestSelftestAllCasesPass(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := runMain(t, "selftest", "--work", dir)
	if code != exitOK {
		t.Fatalf("selftest exit %d\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "failures=0") {
		t.Errorf("selftest failures:\n%s", out)
	}
	for _, stage := range []string{"parse", "cache", "resume"} {
		if !strings.Contains(out, "stage="+stage) {
			t.Errorf("missing stage %s in:\n%s", stage, out)
		}
	}
}

func TestFixturesCommandListsSamples(t *testing.T) {
	dir := t.TempDir()
	code, out, _ := runMain(t, "fixtures", "--out", dir)
	if code != exitOK {
		t.Fatalf("fixtures exit %d", code)
	}
	for _, name := range []string{"eng.srt", "chi.vtt", "case-reversed.srt", "case-bad-drop.vtt",
		"case-replaced.srt", "case-slow.srt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("fixture %s missing: %v", name, err)
		}
	}
	if !strings.Contains(out, "fixtures_dir=") {
		t.Errorf("stdout = %q", out)
	}
}

func TestManifestCompareDetectsDrift(t *testing.T) {
	dir := t.TempDir()
	m, errs := report.Build(report.BuildInput{
		Rate: clock.Rate25, FrameTicks: 3600, TimelineTicks: 10800, Chunk: 2,
		TargetBPS: 800000, FramesDir: "frames", ManifestPath: "manifest.json", VTTName: "track.vtt",
	})
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	other := *m
	other.Frames = []report.Frame{{Index: 0, PTS: 0, SHA256: "deadbeef"}}
	if err := report.Compare(m, &other); err == nil {
		t.Error("differing frame counts must fail comparison")
	}
	_ = dir
}
