package media

import "testing"

func TestPlanSegmentsExactBoundaries(t *testing.T) {
	tm := TrackMeta{Index: 0, DurationUs: 5_000_000}
	segs, err := PlanSegments("studio.mp4", tm, nil, SegmentConfig{CutIntervalUs: 2_000_000})
	if err != nil {
		t.Fatal(err)
	}
	want := []TimeRange{
		{0, 2_000_000}, {2_000_000, 4_000_000}, {4_000_000, 5_000_000},
	}
	if len(segs) != len(want) {
		t.Fatalf("got %d segments, want %d", len(segs), len(want))
	}
	for i, s := range segs {
		if s.Range != want[i] {
			t.Errorf("seg %d range = %v, want %v", i, s.Range, want[i])
		}
		if s.ID == "" || s.Source != "studio.mp4" || s.TrackIndex != 0 {
			t.Errorf("segment identity wrong: %+v", s)
		}
	}
	// Boundaries must be contiguous with no gap or overlap.
	for i := 1; i < len(segs); i++ {
		if segs[i].Range.StartUs != segs[i-1].Range.EndUs {
			t.Errorf("non-contiguous boundary at %d", i)
		}
	}
}

func TestPlanSegmentsDeterministicIDs(t *testing.T) {
	tm := TrackMeta{Index: 2, DurationUs: 1_000_000}
	a, _ := PlanSegments("dir/clip A.mxf", tm, nil, SegmentConfig{CutIntervalUs: 500_000})
	b, _ := PlanSegments("dir/clip A.mxf", tm, nil, SegmentConfig{CutIntervalUs: 500_000})
	if len(a) != len(b) || a[0].ID != b[0].ID {
		t.Fatal("segment IDs not deterministic across runs")
	}
	if a[0].ID != "clip A-t2-s0" {
		t.Fatalf("unexpected id %q", a[0].ID)
	}
}

func TestPlanSegmentsRejectsBadConfig(t *testing.T) {
	tm := TrackMeta{Index: 0, DurationUs: 1_000}
	if _, err := PlanSegments("x.mp4", tm, nil, SegmentConfig{CutIntervalUs: 0}); err == nil {
		t.Fatal("zero interval must error")
	}
}

func TestMapPacketToUsOverflow(t *testing.T) {
	tb, _ := NewRational(1, 90000)
	tm := TrackMeta{Index: 1, TimeBase: tb}
	// A pts close to int64 max cannot survive the *1e6 conversion.
	if _, _, err := MapPacketToUs(tm, 1<<60, 1); err == nil {
		t.Fatal("expected timestamp overflow error")
	} else if se, ok := AsError(err); !ok || se.Kind != KindTimestamp || se.Track != 1 {
		t.Fatalf("overflow error missing provenance: %v", err)
	}
	// A normal packet maps exactly.
	start, end, err := MapPacketToUs(tm, 90000, 45000)
	if err != nil || start != 1_000_000 || end != 1_500_000 {
		t.Fatalf("normal map = [%d,%d) err=%v", start, end, err)
	}
}

func TestDetectSilenceAcrossBlocks(t *testing.T) {
	// Two blocks split inside one continuous silent region; they must merge.
	cfg := SilenceConfig{AmplitudeThreshold: 0.01, MinDurationUs: 300_000, MergeGapUs: 100_000}
	blocks := []AudioBlock{
		{StartUs: 0, FrameStep: 100_000, Peaks: []float64{0.5, 0.0, 0.0}}, // 0-100k audible, 100-300k silent
		{StartUs: 300_000, FrameStep: 100_000, Peaks: []float64{0.0, 0.0, 0.0, 0.6}}, // 300-600k silent
	}
	spans, err := DetectSilence(blocks, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1 merged: %+v", len(spans), spans)
	}
	if spans[0].StartUs != 100_000 || spans[0].EndUs != 600_000 {
		t.Fatalf("merged span = %+v, want [100000,600000)", spans[0])
	}
}

func TestDetectSilenceMinDurationAndGap(t *testing.T) {
	cfg := SilenceConfig{AmplitudeThreshold: 0.01, MinDurationUs: 250_000, MergeGapUs: 50_000}
	blocks := []AudioBlock{
		// 0-200k silent (below min), 200-250k audible (50k gap == merge),
		// 250-600k silent (qualifies).
		{StartUs: 0, FrameStep: 50_000, Peaks: []float64{0, 0, 0, 0, 0.7, 0, 0, 0, 0, 0, 0, 0}},
	}
	spans, err := DetectSilence(blocks, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Gap of exactly MergeGapUs is coalesced, yielding one long silent span.
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1: %+v", len(spans), spans)
	}
	if spans[0].StartUs != 0 || spans[0].EndUs != 600_000 {
		t.Fatalf("span = %+v, want full [0,600000)", spans[0])
	}
}

func TestDetectSilenceRejectsNegativeConfig(t *testing.T) {
	if _, err := DetectSilence(nil, SilenceConfig{MinDurationUs: -1}); err == nil {
		t.Fatal("negative min duration must error")
	}
}

func TestAudioBlockEndOverflow(t *testing.T) {
	// Start close to int64 max; a single frame step pushes past the limit.
	blk := AudioBlock{StartUs: 1<<63 - 10, FrameStep: 1_000_000, Peaks: []float64{0, 0}}
	if _, ok := blk.EndUs(); ok {
		t.Fatal("expected EndUs overflow")
	}
}
