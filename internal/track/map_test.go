package track

import (
	"strings"
	"testing"

	"github.com/asticode/go-astits"

	"mediad/internal/clock"
	"mediad/internal/demux"
)

func testStreams() []demux.StreamInfo {
	return []demux.StreamInfo{
		{PID: 0x100, Kind: demux.KindVideo, StreamType: astits.StreamTypeH264Video},
		{PID: 0x101, Kind: demux.KindAudio, StreamType: astits.StreamTypeAACAudio},
		{PID: 0x102, Kind: demux.KindSubtitle, StreamType: astits.StreamTypePrivateData},
	}
}

func testSamples() ([]demux.Sample, *demux.Timeline) {
	samples := []demux.Sample{
		{PID: 0x100, Kind: demux.KindVideo, PTS: 1000, Position: 0},
		{PID: 0x101, Kind: demux.KindAudio, PTS: 500, Position: 1},
		{PID: 0x100, Kind: demux.KindVideo, PTS: 4000, Position: 2},
	}
	tl := &demux.Timeline{PTS: []int64{1000, 500, 4000}}
	return samples, tl
}

func TestBuildMapping(t *testing.T) {
	s, tl := testSamples()
	m, err := Build(testStreams(), 0x100, s, tl)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Tracks) != 3 {
		t.Fatalf("tracks = %d", len(m.Tracks))
	}
	if m.Anchor != 0x100 {
		t.Fatalf("anchor = %x", m.Anchor)
	}
	var video Track
	for _, tr := range m.Tracks {
		if tr.PID == 0x100 {
			video = tr
		}
	}
	if !video.BaseVideo {
		t.Fatal("anchor not flagged base video")
	}
	if video.SampleCount != 2 || video.FirstPTS != 1000 || video.LastPTS != 4000 {
		t.Fatalf("video track stats: %+v", video)
	}
}

func TestBuildRejectsUndeclaredSample(t *testing.T) {
	s, tl := testSamples()
	s[0].PID = 0x1ff
	_, err := Build(testStreams(), 0x100, s, tl)
	if err == nil || !strings.Contains(err.Error(), "undeclared PID") {
		t.Fatalf("want undeclared PID error, got %v", err)
	}
}

func TestBuildRejectsDuplicateStream(t *testing.T) {
	streams := append(testStreams(), demux.StreamInfo{PID: 0x100, Kind: demux.KindVideo})
	s, tl := testSamples()
	_, err := Build(streams, 0x100, s, tl)
	if err == nil || !strings.Contains(err.Error(), "declared twice") {
		t.Fatalf("want duplicate error, got %v", err)
	}
}

func TestBuildRejectsEmptyVideo(t *testing.T) {
	streams := []demux.StreamInfo{
		{PID: 0x100, Kind: demux.KindVideo, StreamType: astits.StreamTypeH264Video},
		{PID: 0x101, Kind: demux.KindAudio, StreamType: astits.StreamTypeAACAudio},
	}
	tl := &demux.Timeline{PTS: []int64{500}}
	s := []demux.Sample{{PID: 0x101, Kind: demux.KindAudio}}
	_, err := Build(streams, 0, s, tl)
	if err == nil || !strings.Contains(err.Error(), "no payload samples") {
		t.Fatalf("want empty video error, got %v", err)
	}
}

func TestBuildRejectsBadPCRPID(t *testing.T) {
	s, tl := testSamples()
	_, err := Build(testStreams(), 0x1fe, s, tl)
	if err == nil || !strings.Contains(err.Error(), "PCR PID") {
		t.Fatalf("want PCR PID error, got %v", err)
	}
}

func TestBuildRejectsTimelineMismatch(t *testing.T) {
	s, tl := testSamples()
	tl.PTS = tl.PTS[:1]
	_, err := Build(testStreams(), 0, s, tl)
	if err == nil || !strings.Contains(err.Error(), "timeline") {
		t.Fatalf("want timeline error, got %v", err)
	}
}

func TestNormalizeStart(t *testing.T) {
	b := clock.NewBase(clock.Rate25)
	// 5s start at 25fps snapshots to a frame boundary at or before it.
	off := NormalizeStart(5*90000, b)
	if off > 0 {
		t.Fatalf("offset pushes earlier than source: %d", off)
	}
	if off < -b.TicksForFrames(1) {
		t.Fatalf("offset moves start by more than one frame: %d", off)
	}
	if NormalizeStart(0, b) != 0 || NormalizeStart(-5, b) != 0 {
		t.Fatal("zero/negative start must not shift")
	}
}

func TestAlignCueWithinTolerance(t *testing.T) {
	for _, r := range []clock.Rate{clock.Rate24, clock.Rate25, clock.Rate30, clock.Rate2997} {
		b := clock.NewBase(r)
		limit := b.TicksForFrames(1)
		for tick := int64(0); tick < 90000; tick += 137 {
			al := AlignCue(tick, b)
			if al.Error > Tolerance(b) {
				t.Fatalf("rate %v tick %d residual %d exceeds tolerance", r, tick, al.Error)
			}
			_ = limit
			if !ToleranceOK(al.Error, b) {
				t.Fatalf("rate %v tick %d rejected inside tolerance", r, tick)
			}
		}
	}
}

func TestToleranceIsTighterLimit(t *testing.T) {
	b := clock.NewBase(clock.Rate24)
	// A 24fps frame is 3750 ticks; 20 ms (1800 ticks) is tighter.
	if got := Tolerance(b); got != 1800 {
		t.Fatalf("24fps tolerance = %d, want 1800", got)
	}
	if !ToleranceOK(1800, b) || ToleranceOK(1801, b) {
		t.Fatal("tolerance boundary wrong for 24fps")
	}
	b30 := clock.NewBase(clock.Rate30)
	if got := Tolerance(b30); got != 1800 {
		t.Fatalf("30fps tolerance = %d, want 1800", got)
	}
}

func TestRoleFor(t *testing.T) {
	cases := map[demux.Kind]Role{
		demux.KindVideo:    RoleVideo,
		demux.KindAudio:    RoleAudio,
		demux.KindSubtitle: RoleSubtitle,
		demux.KindData:     RoleData,
	}
	for k, want := range cases {
		if got := roleFor(k); got != want {
			t.Errorf("roleFor(%s) = %s, want %s", k, got, want)
		}
	}
}
