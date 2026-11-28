package report_test

import (
	"math"
	"path/filepath"
	"testing"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/pipeline"
	"pairflow/internal/render"
	"pairflow/internal/report"
	"pairflow/internal/subtitle"
	"pairflow/internal/timeline"
)

func fixture(t *testing.T, ticks int64, bytesPerFrame int) (*report.Manifest, []pipeline.FrameDigest) {
	t.Helper()
	tpf := clock.Rate25.TicksPerFrame
	n := int(ticks / tpf)
	digests := make([]pipeline.FrameDigest, n)
	for i := 0; i < n; i++ {
		digests[i] = pipeline.FrameDigest{
			Index: i, FrameNumber: int64(i), PTS: int64(i) * tpf,
			SHA256: render.Sum([]byte{byte(i % 7)}), Bytes: bytesPerFrame,
			ActiveCues: i % 3, Empty: i%3 == 0, Changed: 100,
		}
	}
	m, errs := report.Build(report.BuildInput{
		Rate: clock.Rate25, FrameTicks: tpf, TimelineTicks: ticks, Chunk: 4,
		TargetBPS: 800000, Frames: digests,
		VTT: []byte("WEBVTT\n"), VTTCues: 3, VTTCueFirst: 0, VTTCueLastEnd: ticks,
		Truncated: 1, FramesDir: "frames", ManifestPath: "manifest.json", VTTName: "track.vtt",
		Sources: []report.Source{{Name: "eng.srt", Track: "eng", SHA256: "aa", Cues: 2}},
		Tracks:  []timeline.Track{{Name: "eng", Priority: 0}, {Name: "chi", Priority: 1}},
	})
	if len(errs) != 0 {
		t.Fatalf("build errors: %v", errs)
	}
	return m, digests
}

func TestBuildComputesStatsAndBitrate(t *testing.T) {
	ticks := int64(3600 * 100)
	m, digests := fixture(t, ticks, 2000)
	if m.Stats.Frames != 100 {
		t.Fatalf("frames = %d", m.Stats.Frames)
	}
	if m.Stats.FrameBytes != 200000 {
		t.Errorf("frame bytes = %d", m.Stats.FrameBytes)
	}
	// 200000 bytes over 4 s = 400 kbps.
	if got := m.Bitrate.ActualBPS; got != 400000 {
		t.Errorf("actual bps = %d, want 400000", got)
	}
	if math.Abs(m.Bitrate.DeltaPct-(-50)) > 0.01 {
		t.Errorf("delta = %v, want -50", m.Bitrate.DeltaPct)
	}
	if m.Bitrate.TotalBytes != 200000 || m.Bitrate.DurationTicks != ticks {
		t.Errorf("bitrate inputs = %+v", m.Bitrate)
	}
	if len(m.Frames) != len(digests) {
		t.Fatal("frame list truncated")
	}
	if m.Tracks[0] != "eng" || m.Tracks[1] != "chi" {
		t.Errorf("tracks = %v", m.Tracks)
	}
}

func TestBuildRejectsOffGridFrame(t *testing.T) {
	tpf := clock.Rate25.TicksPerFrame
	bad := []pipeline.FrameDigest{
		{Index: 0, PTS: 0, SHA256: "x", Bytes: 10},
		{Index: 1, PTS: tpf + 1, SHA256: "y", Bytes: 10},
	}
	_, errs := report.Build(report.BuildInput{
		Rate: clock.Rate25, FrameTicks: tpf, TimelineTicks: 2 * tpf, Frames: bad,
		TargetBPS: 800000, VTT: []byte("WEBVTT\n"),
	})
	if len(errs) == 0 {
		t.Fatal("off-grid PTS must be rejected")
	}
	fe, ok := fault.As(errs[0])
	if !ok || fe.Stage != fault.StageManifest || fe.Code != "E_MANIFEST_GRID" {
		t.Errorf("fault = %+v", errs[0])
	}
	if fe.Offset != tpf+1 {
		t.Errorf("offset = %d, want offending PTS", fe.Offset)
	}
}

func TestBuildRejectsFrameOrderGap(t *testing.T) {
	tpf := clock.Rate25.TicksPerFrame
	frames := []pipeline.FrameDigest{
		{Index: 0, PTS: 0, SHA256: "a", Bytes: 10},
		{Index: 2, PTS: 2 * tpf, SHA256: "c", Bytes: 10},
	}
	_, errs := report.Build(report.BuildInput{
		Rate: clock.Rate25, FrameTicks: tpf, TimelineTicks: 3 * tpf, Frames: frames,
		TargetBPS: 800000, VTT: []byte("WEBVTT\n"),
	})
	if len(errs) == 0 {
		t.Fatal("frame order gap must be rejected")
	}
}

func TestWriteLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	m, _ := fixture(t, 3600*10, 500)
	path := filepath.Join(dir, "manifest.json")
	if err := report.Write(m, path); err != nil {
		t.Fatal(err)
	}
	back, err := report.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if back.Stats.Frames != m.Stats.Frames || back.Bitrate.ActualBPS != m.Bitrate.ActualBPS {
		t.Errorf("round trip = %+v", back)
	}
	if back.Payload.VTTSHA256 != m.Payload.VTTSHA256 {
		t.Error("payload digest changed across write/load")
	}
}

func TestCompareEqualAndDiff(t *testing.T) {
	a, _ := fixture(t, 3600*5, 300)
	b, _ := fixture(t, 3600*5, 300)
	if err := report.Compare(a, b); err != nil {
		t.Errorf("identical manifests: %v", err)
	}
	c := *b
	c.Frames = append([]report.Frame{}, b.Frames...)
	c.Frames[2].SHA256 = "0000"
	if err := report.Compare(a, &c); err == nil {
		t.Error("frame hash drift must fail comparison")
	}
}

func TestVTTTruncationFeedsManifest(t *testing.T) {
	cues := []subtitle.Cue{
		{Track: "a", Start: 0, End: 90000, Text: "one"},
		{Track: "a", Start: 7200, End: 180000, Text: "tail"},
	}
	out := subtitle.RenderVTT(cues, 14400)
	m, errs := report.Build(report.BuildInput{
		Rate: clock.Rate25, FrameTicks: 3600, TimelineTicks: 14400, Chunk: 2,
		VTT: out.Data, VTTCues: out.CueCount, Truncated: out.Truncated,
		VTTCueFirst: out.FirstTick, VTTCueLastEnd: out.LastEndTick,
		TargetBPS: 800000, ManifestPath: "manifest.json", VTTName: "track.vtt",
	})
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if m.Truncated != 2 || m.Alignment.CueLastEndTick != 14400 {
		t.Errorf("manifest cue alignment = %+v truncated=%d", m.Alignment, m.Truncated)
	}
}
