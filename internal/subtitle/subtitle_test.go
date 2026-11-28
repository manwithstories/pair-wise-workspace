package subtitle_test

import (
	"strings"
	"testing"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/subtitle"
)

const srtSample = `1
00:00:01,000 --> 00:00:03,500
Hello   world
second line

2
00:00:04,000 --> 00:00:06,000
Mixed  rates

3
00:00:06,500 --> 00:00:09,000
tail cue
`

const vttSample = `WEBVTT - delivery track

NOTE this is a comment
ignored text

STYLE
::cue { color: red }

intro
00:00:01.000 --> 00:00:03.500 align:start position:10%
Hello   world
second line

00:04.000 --> 00:06.000
Mixed  rates
`

func TestParseSRT(t *testing.T) {
	cues, err := subtitle.Parse([]byte(srtSample), subtitle.ParseOptions{
		Source: "a.srt", Track: "t1", Rate: clock.Rate25,
	})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(cues) != 3 {
		t.Fatalf("got %d cues, want 3", len(cues))
	}
	if cues[0].Start != 90000 || cues[0].End != 315000 {
		t.Errorf("cue 0 ticks = %d..%d", cues[0].Start, cues[0].End)
	}
	if cues[0].Text != "Hello world\nsecond line" {
		t.Errorf("normalized text = %q", cues[0].Text)
	}
	if cues[0].SourceLine != 1 || cues[0].Track != "t1" || cues[0].Source != "a.srt" {
		t.Errorf("cue metadata wrong: %+v", cues[0])
	}
}

func TestParseVTT(t *testing.T) {
	cues, err := subtitle.Parse([]byte(vttSample), subtitle.ParseOptions{
		Source: "b.vtt", Rate: clock.Rate2997,
	})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(cues) != 2 {
		t.Fatalf("got %d cues, want 2", len(cues))
	}
	if cues[1].Start != 360000 || cues[1].End != 540000 {
		t.Errorf("cue 1 ticks = %d..%d", cues[1].Start, cues[1].End)
	}
	if cues[0].Track != "b.vtt" {
		t.Errorf("default track = %q", cues[0].Track)
	}
}

func TestParseRejectsZeroAndReversed(t *testing.T) {
	_, err := subtitle.Parse([]byte("1\n00:00:05,000 --> 00:00:02,000\nx\n"), subtitle.ParseOptions{
		Source: "rev.srt", Rate: clock.Rate25,
	})
	if err == nil {
		t.Fatal("reversed cue must be rejected")
	}
	if !fault.Is(err, "E_SRT_TIME") {
		t.Errorf("error code = %v", err)
	}
	if fe, _ := fault.As(err); fe.Offset != 2 {
		t.Errorf("offset = %d, want line 2", fe.Offset)
	}

	_, err = subtitle.Parse([]byte("1\n00:00:05,000 --> 00:00:05,000\nx\n"), subtitle.ParseOptions{
		Source: "zero.srt", Rate: clock.Rate25,
	})
	if err == nil {
		t.Fatal("zero-length cue must be rejected")
	}
}

func TestParseTimestampExact(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"00:00:01,000", 90000},
		{"00:00:01,001", 90000 + 90},
		{"01:02:03,456", (3600+120+3)*90000 + 456*90},
		{"01:02:03.004", (3600+120+3)*90000 + 4*90},
		{"00:04.000", 4 * 90000},
	}
	for _, c := range cases {
		got, err := subtitle.ParseTimestamp(c.in)
		if err != nil {
			t.Fatalf("ParseTimestamp(%q): %v", c.in, err)
		}
		if got != c.want {
			t.Errorf("ParseTimestamp(%q) = %d, want %d", c.in, got, c.want)
		}
	}
	for _, bad := range []string{"00:00:01", "00:00:01,1", "00:00:01,12", "00:99:00,000", "aa:bb:cc,ddd"} {
		if _, err := subtitle.ParseTimestamp(bad); err == nil {
			t.Errorf("ParseTimestamp(%q) accepted", bad)
		}
	}
}

func TestParseTruncatedVTTReportsLine(t *testing.T) {
	data := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nok\n\nstray-id\n"
	_, err := subtitle.Parse([]byte(data), subtitle.ParseOptions{Source: "trunc.vtt", Rate: clock.Rate25})
	if err == nil {
		t.Fatal("truncated identifier must be rejected")
	}
	fe, ok := fault.As(err)
	if !ok || fe.Code != "E_VTT_TRUNCATED" || fe.Offset != 6 {
		t.Errorf("error = %+v", fe)
	}
}

func TestParseErrorsCarryStageAndSource(t *testing.T) {
	_, err := subtitle.Parse([]byte("WEBVTT\n\nnot a cue\n"), subtitle.ParseOptions{
		Source: "bad.vtt", Track: "bad", Rate: clock.Rate25,
	})
	if err == nil {
		t.Fatal("expected a parse rejection")
	}
	fe, ok := fault.As(err)
	if !ok {
		t.Fatalf("not a fault.Error: %v", err)
	}
	if fe.Stage != fault.StageParse || fe.Source != "bad.vtt" || fe.Track != "bad" {
		t.Errorf("fault context = %+v", fe)
	}
}

func TestRenderVTTTruncatesTail(t *testing.T) {
	// Limit is millisecond-aligned in the shared timeline (6000 * 90 ticks).
	cues := []subtitle.Cue{
		{Track: "a", Start: 90000, End: 315000, Text: "one"},
		{Track: "b", Start: 419940, End: 540090, Text: "tail crosses limit"},
	}
	out := subtitle.RenderVTT(cues, 540000)
	if out.CueCount != 2 || out.Truncated != 1 {
		t.Errorf("counts = %d, truncated = %d", out.CueCount, out.Truncated)
	}
	text := string(out.Data)
	if !strings.HasPrefix(text, "WEBVTT\n") {
		t.Fatal("missing header")
	}
	if !strings.Contains(text, "00:00:06.000") {
		t.Errorf("truncated end not at limit:\n%s", text)
	}
	if out.SkewTicks != 0 {
		t.Errorf("skew = %d on millisecond-aligned ticks", out.SkewTicks)
	}
}

func TestRenderVTTSkewOnSubMillisecondTicks(t *testing.T) {
	out := subtitle.RenderVTT([]subtitle.Cue{
		{Track: "a", Start: 90000 + 1, End: 180000 + 2, Text: "x"},
	}, 200000)
	if out.SkewTicks != 3 {
		t.Errorf("skew = %d, want 3", out.SkewTicks)
	}
}

func TestRenderVTTDropsCuesBeyondLimit(t *testing.T) {
	out := subtitle.RenderVTT([]subtitle.Cue{
		{Track: "a", Start: 900000, End: 1000000, Text: "late"},
	}, 600000)
	if out.CueCount != 0 || out.Truncated != 0 {
		t.Errorf("off-timeline cue emitted: %+v", out)
	}
	if !strings.Contains(string(out.Data), "WEBVTT") {
		t.Error("header must survive")
	}
}

func TestCueAtDeterministicTrackOrder(t *testing.T) {
	cues := []subtitle.Cue{
		{Track: "z", Start: 0, End: 1000},
		{Track: "a", Start: 0, End: 1000},
	}
	hit := subtitle.CueAt(cues, 500)
	if len(hit) != 2 || hit[0].Track != "a" || hit[1].Track != "z" {
		t.Errorf("CueAt order = %+v", hit)
	}
}

func TestRenderVTTRoundTrips(t *testing.T) {
	cues := []subtitle.Cue{{Track: "a", Start: 90000, End: 270000, Text: "hello\nworld"}}
	out := subtitle.RenderVTT(cues, 400000)
	back, err := subtitle.Parse(out.Data, subtitle.ParseOptions{Source: "rt.vtt", Rate: clock.Rate25})
	if err != nil {
		t.Fatalf("re-parse: %v\n%s", err, out.Data)
	}
	if len(back) != 1 || back[0].Start != 90000 || back[0].End != 270000 || back[0].Text != "hello\nworld" {
		t.Errorf("round trip = %+v", back)
	}
}
