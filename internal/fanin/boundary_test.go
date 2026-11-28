package fanin

import (
	"errors"
	"testing"

	"archivist/internal/demux"
	"archivist/internal/model"
	"archivist/internal/repair"
)

func vFrame(seq, win int64, pts int64, rend string) *demux.Record {
	return &demux.Record{Kind: demux.KindFrame, TrackID: "v0", Rendition: rend, Seq: seq,
		Window: win, PTS: model.MustRat(pts, 1), Duration: model.MustRat(3003, 1)}
}

func aBlock(seq, win, start, count int64, pts int64) *demux.Record {
	return &demux.Record{Kind: demux.KindAudio, TrackID: "a0", Seq: seq, Window: win,
		SampleStart: start, SampleCount: count, PTS: model.MustRat(pts, 1)}
}

func TestCheckAlignedRenditions(t *testing.T) {
	master := []*demux.Record{vFrame(0, 0, 90000, "master"), vFrame(1, 0, 93003, "master"),
		vFrame(2, 1, 96006, "master"), vFrame(3, 1, 99009, "master")}
	proxy := []*demux.Record{vFrame(0, 0, 90000, "proxy180"), vFrame(1, 0, 93003, "proxy180"),
		vFrame(2, 1, 96006, "proxy180"), vFrame(3, 1, 99009, "proxy180")}
	audio := []*demux.Record{aBlock(0, 0, 0, 1024, 90000), aBlock(1, 1, 1024, 1024, 96006)}
	rep := &repair.Report{Windows: []*repair.WindowResult{{Status: repair.StatusVerified}}}
	got, err := Check("v0", "a0",
		map[string][]*demux.Record{"master": master, "proxy180": proxy}, audio, rep)
	if err != nil {
		t.Fatalf("aligned timelines rejected: %v", err)
	}
	if got.FrameCount != 4 || got.AudioBlocks != 2 || got.SampleSpan != 2048 {
		t.Fatalf("report wrong: %+v", got)
	}
	if got.FirstPTS.Cmp(model.MustRat(90000, 1)) != 0 {
		t.Fatal("non-zero first PTS must be preserved")
	}
}

func TestCheckDetectsEdgeDivergence(t *testing.T) {
	master := []*demux.Record{vFrame(0, 0, 90000, "master"), vFrame(1, 0, 93003, "master")}
	proxy := []*demux.Record{vFrame(0, 0, 90000, "p"), vFrame(1, 0, 93500, "p")} // wrong last edge
	_, err := Check("v0", "", map[string][]*demux.Record{"master": master, "p": proxy}, nil, nil)
	if !errors.Is(err, model.ErrBoundary) {
		t.Fatalf("want boundary fault, got %v", err)
	}
}

func TestCheckDetectsSequenceGap(t *testing.T) {
	master := []*demux.Record{vFrame(0, 0, 90000, "master"), vFrame(2, 0, 96006, "master")}
	_, err := Check("v0", "", map[string][]*demux.Record{"master": master}, nil, nil)
	if !errors.Is(err, model.ErrBoundary) {
		t.Fatalf("gap not detected: %v", err)
	}
}

func TestCheckAudioSampleDiscontinuity(t *testing.T) {
	master := []*demux.Record{vFrame(0, 0, 90000, "master"), vFrame(1, 1, 96006, "master")}
	audio := []*demux.Record{aBlock(0, 0, 0, 1024, 90000), aBlock(1, 1, 2000, 1024, 96006)}
	_, err := Check("v0", "a0", map[string][]*demux.Record{"master": master}, audio, nil)
	if !errors.Is(err, model.ErrBoundary) {
		t.Fatalf("audio sample gap not detected: %v", err)
	}
}

func TestCheckAVSyncMeasured(t *testing.T) {
	master := []*demux.Record{vFrame(0, 0, 90000, "master")}
	// 90 ticks offset = 1.0 ms.
	audio := []*demux.Record{aBlock(0, 0, 0, 1024, 90090)}
	got, err := Check("v0", "a0", map[string][]*demux.Record{"master": master}, audio, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.AVSyncMaxMs < 0.999 || got.AVSyncMaxMs > 1.001 {
		t.Fatalf("AV sync = %v ms", got.AVSyncMaxMs)
	}
}

func TestCheckReportsOpenRecoveryRange(t *testing.T) {
	master := []*demux.Record{vFrame(0, 0, 90000, "master")}
	rep := &repair.Report{Windows: []*repair.WindowResult{
		{Key: "v0|master|0", Status: repair.StatusUnrecoverable},
	}}
	got, err := Check("v0", "", map[string][]*demux.Record{"master": master}, nil, rep)
	if err != nil {
		t.Fatalf("open windows are reported, not boundary faults: %v", err)
	}
	if len(got.OpenWindows) != 1 {
		t.Fatalf("open window not reported: %+v", got)
	}
}
