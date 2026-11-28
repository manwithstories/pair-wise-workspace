package subtitle

import (
	"fmt"
	"strings"
	"testing"

	"relaycheck/internal/clock"
)

const srtSample = `1
00:00:01,000 --> 00:00:02,500
hello world

2
00:00:03,000 --> 00:00:04,000
second cue

`

// feedAll writes data to write() in chunks of size n, then closes.
func feedAll(data string, chunk int, write func([]byte), closeFn func()) {
	for i := 0; i < len(data); i += chunk {
		end := i + chunk
		if end > len(data) {
			end = len(data)
		}
		write([]byte(data[i:end]))
	}
	closeFn()
}

func TestSRTAcrossArbitraryChunks(t *testing.T) {
	want := []Cue{
		{Start: clock.R(1000, 1000), End: clock.R(2500, 1000), Text: "hello world"},
		{Start: clock.R(3000, 1000), End: clock.R(4000, 1000), Text: "second cue"},
	}
	for _, chunk := range []int{1, 3, 7, 64, len(srtSample)} {
		p := NewSRTParser("edge-1", "subs")
		feedAll(srtSample, chunk, p.Write, p.Close)
		if len(p.Errors) != 0 {
			t.Fatalf("chunk=%d errors: %+v", chunk, p.Errors)
		}
		got := p.Cues()
		if len(got) != len(want) {
			t.Fatalf("chunk=%d cues=%d, want %d", chunk, len(got), len(want))
		}
		for i, c := range got {
			if c != want[i] {
				t.Errorf("chunk=%d cue %d = %+v, want %+v", chunk, i, c, want[i])
			}
		}
	}
}

func TestSRTBadTimestampSkippedWithOffset(t *testing.T) {
	good1 := "1\n00:00:01,000 --> 00:00:02,000\nok one\n\n"
	bad := "2\n00:XX:03,000 --> 00:00:04,000\nbroken\n\n"
	good2 := "3\n00:00:05,000 --> 00:00:06,000\nok two\n\n"
	data := good1 + bad + good2
	p := NewSRTParser("edge-1", "subs")
	feedAll(data, 5, p.Write, p.Close)

	cues := p.Cues()
	if len(cues) != 2 || cues[0].Text != "ok one" || cues[1].Text != "ok two" {
		t.Fatalf("cues = %+v", cues)
	}
	if len(p.Errors) != 1 {
		t.Fatalf("errors = %+v", p.Errors)
	}
	err := p.Errors[0]
	wantOff := int64(len(good1) + len("2\n"))
	if err.Offset != clock.R(wantOff, 1) {
		t.Errorf("error offset = %s, want %d", err.Offset, wantOff)
	}
	if err.Code != "BAD_TIMESTAMP" || err.Node != "edge-1" || err.Track != "subs" {
		t.Errorf("bad attribution: %+v", err)
	}
}

func TestVTTTruncatedCueRecovery(t *testing.T) {
	data := "WEBVTT\n\n" +
		"00:00:01.000 --> 00:00:02.000\nfirst\n\n" +
		"00:00:03.500 --> 00:00:0\n" + // truncated timestamp line, then EOF
		""
	p := NewVTTParser("edge-2", "subs")
	feedAll(data, 4, p.Write, p.Close)
	cues := p.Cues()
	if len(cues) != 1 || cues[0].Text != "first" {
		t.Fatalf("cues = %+v", cues)
	}
	if len(p.Errors) != 1 || p.Errors[0].Code != "BAD_TIMESTAMP" {
		t.Fatalf("errors = %+v", p.Errors)
	}
	wantOff := int64(strings.Index(data, "00:00:03.500"))
	if p.Errors[0].Offset != clock.R(wantOff, 1) {
		t.Errorf("error offset = %s, want %d", p.Errors[0].Offset, wantOff)
	}
}

func TestVTTShortFormAndSettings(t *testing.T) {
	data := "WEBVTT\n\nintro note\n\n00:01.500 --> 00:03.000 align:start position:0%\nshort form\n"
	p := NewVTTParser("n", "subs")
	feedAll(data, 1024, p.Write, p.Close)
	cues := p.Cues()
	if len(cues) != 1 {
		t.Fatalf("cues = %+v", cues)
	}
	if cues[0].Start != clock.R(1500, 1000) || cues[0].End != clock.R(3000, 1000) {
		t.Errorf("times = %s..%s", cues[0].Start, cues[0].End)
	}
}

func TestSplitCuesAcrossBoundaries(t *testing.T) {
	cuts := []clock.Rational{clock.R(0, 1), clock.R(2, 1), clock.R(4, 1)}
	cues := []Cue{
		{Start: clock.R(500, 1000), End: clock.R(1500, 1000), Text: "a"},
		{Start: clock.R(1500, 1000), End: clock.R(3500, 1000), Text: "spanning"},
		{Start: clock.R(3600, 1000), End: clock.R(3900, 1000), Text: "b"},
	}
	segs := SplitCues(cues, cuts)
	if len(segs) != 2 {
		t.Fatalf("segments = %d", len(segs))
	}
	if len(segs[0]) != 2 || len(segs[1]) != 2 {
		t.Fatalf("split = %+v", segs)
	}
	span := segs[0][1]
	if span.Text != "spanning" || span.End != clock.R(2, 1) {
		t.Errorf("first half = %+v", span)
	}
	span2 := segs[1][0]
	if span2.Text != "spanning" || span2.Start != clock.R(2, 1) || span2.End != clock.R(3500, 1000) {
		t.Errorf("second half = %+v", span2)
	}
}

func TestRenderVTTRoundTrip(t *testing.T) {
	cues := []Cue{
		{Start: clock.R(2001, 1000), End: clock.R(2500, 1000), Text: "x"},
	}
	doc := RenderVTT(cues, clock.R(2, 1))
	if !strings.Contains(doc, "00:00:00.001 --> 00:00:00.500") {
		t.Errorf("doc = %q", doc)
	}
	p := NewVTTParser("n", "subs")
	feedAll(doc, 3, p.Write, p.Close)
	got := p.Cues()
	if len(got) != 1 || got[0].Start != clock.R(1, 1000) {
		t.Errorf("round trip = %+v errors=%+v", got, p.Errors)
	}
}

func TestSplitCuesDeterministicOrder(t *testing.T) {
	cuts := []clock.Rational{clock.R(0, 1), clock.R(1, 1), clock.R(2, 1), clock.R(3, 1)}
	var cues []Cue
	for i := 0; i < 6; i++ {
		cues = append(cues, Cue{
			Start: clock.R(int64(i*400), 1000),
			End:   clock.R(int64(i*400+300), 1000),
			Text:  fmt.Sprintf("c%d", i),
		})
	}
	a := SplitCues(cues, cuts)
	b := SplitCues(cues, cuts)
	if fmt.Sprintf("%v", a) != fmt.Sprintf("%v", b) {
		t.Error("split not deterministic")
	}
}
