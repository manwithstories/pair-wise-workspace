package pipeline

import (
	"testing"

	"archivist/internal/demux"
	"archivist/internal/fanin"
	"archivist/internal/mapping"
	"archivist/internal/model"
	"archivist/internal/repair"
)

// TestBoundaryFaultMapsToExit4 exercises the fan-in path with a sequence gap,
// which must surface as a CodeBoundary fault and therefore exit code 4.
func TestBoundaryFaultMapsToExit4(t *testing.T) {
	// Two frames with a missing seq 1: contiguous timeline check must fail.
	frames := map[string][]*demux.Record{
		"master": {
			{Kind: demux.KindFrame, TrackID: "v0", Rendition: "master", Seq: 0, Window: 0,
				PTS: model.MustRat(90000, 1), Duration: model.MustRat(3003, 1)},
			{Kind: demux.KindFrame, TrackID: "v0", Rendition: "master", Seq: 2, Window: 0,
				PTS: model.MustRat(96006, 1), Duration: model.MustRat(3003, 1)},
		},
	}
	cfg := mapping.Config{Tracks: []mapping.Track{
		{ID: "v0", Kind: mapping.KindVideo, Renditions: []string{"master"}},
	}}
	_ = cfg
	_, err := fanin.Check("v0", "", frames, nil, &repair.Report{})
	if err == nil {
		t.Fatal("sequence gap must be a boundary fault")
	}
	classified := classifyError(err)
	if Code(classified) != ExitClockBoundary {
		t.Fatalf("boundary fault code = %d, want %d", Code(classified), ExitClockBoundary)
	}
}

// TestClockFaultMapsToExit4 uses a non-monotonic PTS to trigger the clock code.
func TestClockFaultMapsToExit4(t *testing.T) {
	frames := map[string][]*demux.Record{
		"master": {
			{Kind: demux.KindFrame, TrackID: "v0", Rendition: "master", Seq: 0, Window: 0,
				PTS: model.MustRat(90000, 1), Duration: model.MustRat(3003, 1)},
			{Kind: demux.KindFrame, TrackID: "v0", Rendition: "master", Seq: 1, Window: 0,
				PTS: model.MustRat(89000, 1), Duration: model.MustRat(3003, 1)},
		},
	}
	_, err := fanin.Check("v0", "", frames, nil, &repair.Report{})
	if err == nil {
		t.Fatal("backwards PTS must be a clock fault")
	}
	if Code(classifyError(err)) != ExitClockBoundary {
		t.Fatalf("clock fault code = %d, want %d", Code(classifyError(err)), ExitClockBoundary)
	}
}
