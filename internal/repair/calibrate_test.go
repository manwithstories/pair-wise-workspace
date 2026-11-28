package repair

import (
	"testing"

	"metaflow/internal/manifest"
	"metaflow/internal/model"
)

func anchor(src, prog int64) manifest.Anchor {
	return manifest.Anchor{SourceTick: src, ProgramTick: prog}
}

func mustCalibrator(t *testing.T, anchors []manifest.Anchor, ts, progTS uint32) *Calibrator {
	t.Helper()
	c, err := New(manifest.Track{TrackID: 7, Timescale: ts, Anchors: anchors}, progTS)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestCalibrateExactAtAnchors(t *testing.T) {
	c := mustCalibrator(t, []manifest.Anchor{anchor(0, 0), anchor(1000, 1000)}, 1000, 1000)
	for _, tc := range []struct{ src, want int64 }{
		{0, 0},
		{1_000_000_000, 1_000_000_000},
	} {
		ev, err := c.Calibrate(model.Record{SourceNs: tc.src})
		if err != nil {
			t.Fatal(err)
		}
		if ev.TimeNs != tc.want || ev.CorrectionNs != 0 {
			t.Fatalf("src=%d got time=%d corr=%d", tc.src, ev.TimeNs, ev.CorrectionNs)
		}
	}
}

func TestCalibrateInterpolatesAndReportsCorrection(t *testing.T) {
	// Source 0..2s maps to program 1..2s: drift shrinks linearly from -1s to 0.
	c := mustCalibrator(t, []manifest.Anchor{anchor(0, 1000), anchor(2000, 2000)}, 1000, 1000)
	ev, err := c.Calibrate(model.Record{SourceNs: 1_000_000_000, SourceOffset: 42})
	if err != nil {
		t.Fatal(err)
	}
	if ev.TimeNs != 1_500_000_000 {
		t.Fatalf("time=%d", ev.TimeNs)
	}
	if ev.CorrectionNs != 500_000_000 {
		t.Fatalf("corr=%d", ev.CorrectionNs)
	}
	if ev.AnchorSeg != 0 || ev.SourceOffset != 42 {
		t.Fatalf("seg=%d offset=%d", ev.AnchorSeg, ev.SourceOffset)
	}
}

func TestCalibrateUsesPerSegmentRate(t *testing.T) {
	// Segment 0 doubles the rate, segment 1 is 1:1.
	c := mustCalibrator(t, []manifest.Anchor{
		anchor(0, 0), anchor(1000, 2000), anchor(3000, 4000),
	}, 1000, 1000)
	ev, err := c.Calibrate(model.Record{SourceNs: 500_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if ev.TimeNs != 1_000_000_000 || ev.AnchorSeg != 0 {
		t.Fatalf("seg0 time=%d seg=%d", ev.TimeNs, ev.AnchorSeg)
	}
	ev, err = c.Calibrate(model.Record{SourceNs: 2_000_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if ev.TimeNs != 3_000_000_000 || ev.AnchorSeg != 1 {
		t.Fatalf("seg1 time=%d seg=%d", ev.TimeNs, ev.AnchorSeg)
	}
}

func TestCalibrateRejectsExtrapolation(t *testing.T) {
	c := mustCalibrator(t, []manifest.Anchor{anchor(1000, 0), anchor(2000, 1000)}, 1000, 1000)
	for _, src := range []int64{999_000_000, 2_000_000_001} {
		_, err := c.Calibrate(model.Record{SourceNs: src, SourceOffset: 9})
		me, ok := model.AsMediaError(err)
		if !ok || me.Code != model.CodeAnchorRange {
			t.Fatalf("src=%d err=%v", src, err)
		}
		if !me.HasOffset || me.Offset != 9 || !me.HasTime {
			t.Fatalf("missing location: %v", me)
		}
	}
}

func TestCalibrateRejectsLargeCorrection(t *testing.T) {
	// Every interior point drifts by more than five seconds.
	c := mustCalibrator(t, []manifest.Anchor{anchor(0, 0), anchor(1000, 12000)}, 1000, 1000)
	_, err := c.Calibrate(model.Record{SourceNs: 500_000_000})
	me, ok := model.AsMediaError(err)
	if !ok || me.Code != model.CodeCorrectionTooBig {
		t.Fatalf("err=%v", err)
	}
}

func TestNewRejectsRegressingAnchors(t *testing.T) {
	for _, anchors := range [][]manifest.Anchor{
		{anchor(100, 0), anchor(100, 10)},
		{anchor(100, 0), anchor(200, 0)},
	} {
		_, err := New(manifest.Track{TrackID: 1, Timescale: 1000, Anchors: anchors}, 1000)
		me, ok := model.AsMediaError(err)
		if !ok || me.Code != model.CodeAnchorOrder {
			t.Fatalf("anchors=%v err=%v", anchors, err)
		}
	}
}

func TestNewRejectsAnchorOverflow(t *testing.T) {
	_, err := New(manifest.Track{TrackID: 1, Timescale: 1, Anchors: []manifest.Anchor{
		anchor(0, 0), anchor(1<<62, 1<<62),
	}}, 1000)
	me, ok := model.AsMediaError(err)
	if !ok || me.Code != model.CodeNumericOverflow {
		t.Fatalf("err=%v", err)
	}
}

func TestCalibrateIsMonotonic(t *testing.T) {
	c := mustCalibrator(t, []manifest.Anchor{anchor(0, 250), anchor(4000, 1000), anchor(9000, 4500)}, 1000, 1000)
	var prev int64 = -1
	for src := int64(0); src <= 9_000_000_000; src += 7_000_000 {
		ev, err := c.Calibrate(model.Record{SourceNs: src})
		if err != nil {
			t.Fatalf("src=%d: %v", src, err)
		}
		if ev.TimeNs < prev {
			t.Fatalf("non-monotonic program time at src=%d: %d < %d", src, ev.TimeNs, prev)
		}
		prev = ev.TimeNs
	}
}

func TestSegmentsCopyIsolation(t *testing.T) {
	c := mustCalibrator(t, []manifest.Anchor{anchor(0, 0), anchor(1000, 1000)}, 1000, 1000)
	segs := c.Segments()
	segs[0].SourceNs = 123
	if c.Segments()[0].SourceNs != 0 {
		t.Fatal("Segments leaked internal slice")
	}
}
