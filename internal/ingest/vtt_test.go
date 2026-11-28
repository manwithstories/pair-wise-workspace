package ingest

import (
	"strings"
	"testing"

	"archivist/internal/clock"
	"archivist/internal/diag"
)

const sampleVTT = `WEBVTT

NOTE archival note
ignored by parser

intro
00:00:01.000 --> 00:00:03.500 align:middle
First line
Second line

00:00:04.000 --> 00:00:05.000
  Trimmed cue

00:00:07.000 --> 00:00:09.000
Final cue
`

func TestParseWebVTT(t *testing.T) {
	res := ParseWebVTT([]byte(sampleVTT), TrackSubtitles, "in/subs.vtt", "dig")
	if res.Format != "vtt" || res.Track != TrackSubtitles {
		t.Fatalf("meta: %+v", res)
	}
	if len(res.Events) != 3 {
		t.Fatalf("events=%d want 3: %+v", len(res.Events), res.Events)
	}
	if res.Bad != 0 {
		t.Fatalf("unexpected findings: %+v", res.First())
	}
	if res.Events[0].Text != "First line\nSecond line" {
		t.Fatalf("payload %q", res.Events[0].Text)
	}
	if got := res.Events[1].Range; got != (clock.Range{Start: 360000, End: 450000}) {
		t.Fatalf("range %+v", got)
	}
	if res.Events[2].Range.End != 810000 {
		t.Fatalf("end %d", res.Events[2].Range.End)
	}
}

func TestParseSRTCommaFractions(t *testing.T) {
	src := "1\r\n00:00:01,000 --> 00:00:02,000\r\nHello\r\n\r\n2\r\n00:00:03,250 --> 00:00:04,750\r\nWorld\r\n"
	res := ParseSRT([]byte(src), TrackSubtitles, "s.srt", "dig")
	if res.Format != "srt" || len(res.Events) != 2 || res.Bad != 0 {
		t.Fatalf("res=%+v", res)
	}
	if res.Events[1].Range.Start != 292500 {
		t.Fatalf("start %d", res.Events[1].Range.Start)
	}
}

func TestBadCueRecoveryAndOffset(t *testing.T) {
	src := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nok\n\n00:00:09.000 --> 00:00:03.000\nbackwards\n\n00:00:04.000 --> nonsense\nbad end\n\n00:00:05.000 --> 00:00:06.000\nlast\n"
	res := ParseWebVTT([]byte(src), TrackSubtitles, "f.vtt", "dig")
	if len(res.Events) != 2 {
		t.Fatalf("events=%d want 2", len(res.Events))
	}
	if res.Bad != 2 {
		t.Fatalf("bad=%d want 2 first=%v", res.Bad, res.First())
	}
	if res.First() == nil || res.First().Offset != 42 {
		off := int64(-1)
		if res.First() != nil {
			off = res.First().Offset
		}
		t.Fatalf("first finding offset=%d want 74 (%v)", off, res.First())
	}
	if res.First().Kind != diag.KindRegression {
		t.Fatalf("first kind=%s", res.First().Kind)
	}
}

func TestTruncatedSubtitleCue(t *testing.T) {
	// Cue header present but payload never terminated by a blank line and no
	// end time; the timing line itself is valid, so the payload is kept.
	src := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nonly payload"
	res := ParseWebVTT([]byte(src), TrackSubtitles, "f.vtt", "dig")
	if len(res.Events) != 1 {
		t.Fatalf("payload without trailing newline should still parse: %+v", res)
	}

	// Truncated timing without an end timecode.
	src = "WEBVTT\n\n00:00:01.000 -->"
	res = ParseWebVTT([]byte(src), TrackSubtitles, "f.vtt", "dig")
	if res.Bad != 1 || res.First().Offset != 8 {
		t.Fatalf("truncated timing: bad=%d first=%v", res.Bad, res.First())
	}
}

func TestCueLongerThanTimelineIsIsolated(t *testing.T) {
	src := "WEBVTT\n\n00:00:00.000 --> 30:00:00.000\nabsurd span\n\n00:00:01.000 --> 00:00:02.000\nkeep\n"
	res := ParseWebVTT([]byte(src), TrackSubtitles, "f.vtt", "dig")
	if res.Bad != 1 || len(res.Events) != 1 || res.Events[0].Text != "keep" {
		t.Fatalf("bad=%d events=%+v first=%v", res.Bad, res.Events, res.First())
	}
	if res.First().Kind != diag.KindOutOfRange {
		t.Fatalf("kind %s", res.First().Kind)
	}
}

func TestHeaderOnlyVTTIsTruncated(t *testing.T) {
	res := ParseWebVTT([]byte("WEBVTT"), TrackSubtitles, "f.vtt", "dig")
	if res.Bad != 1 || res.First().Kind != diag.KindTruncated {
		t.Fatalf("header only: %+v", res.First())
	}
	res = ParseWebVTT(nil, TrackSubtitles, "f.vtt", "dig")
	if res.Bad != 1 || res.First().Kind != diag.KindTruncated {
		t.Fatalf("empty: %+v", res.First())
	}
}

func TestNonVTTFirstLineIsRecovered(t *testing.T) {
	src := "not a header\n\n00:00:01.000 --> 00:00:02.000\nbody\n"
	res := ParseWebVTT([]byte(src), TrackSubtitles, "f.vtt", "dig")
	if len(res.Events) != 1 || res.Bad != 1 {
		t.Fatalf("events=%d bad=%d", len(res.Events), res.Bad)
	}
	if res.First().Offset != 0 || res.First().Kind != diag.KindCorrupt {
		t.Fatalf("first=%v", res.First())
	}
}

func TestOverflowTimingIsFlagged(t *testing.T) {
	src := "WEBVTT\n\n999999999999999999999:00:00.000 --> 00:00:02.000\nx\n"
	res := ParseWebVTT([]byte(src), TrackSubtitles, "f.vtt", "dig")
	if res.Bad != 1 || res.First().Kind != diag.KindOverflow {
		t.Fatalf("first=%v", res.First())
	}
}

func TestFormatTimecodes(t *testing.T) {
	if got := FormatSRTTime(clock.Ticks(360000)); got != "00:00:04,000" {
		t.Fatalf("srt %q", got)
	}
	if got := FormatVTTTime(clock.Ticks(810000)); got != "00:00:09.000" {
		t.Fatalf("vtt %q", got)
	}
	if got := FormatVTTTime(clock.Ticks(335070360)); got != "01:02:03.004" {
		t.Fatalf("vtt long %q", got)
	}
}

func TestPayloadLimitIsRecoverable(t *testing.T) {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n")
	for i := 0; i < 12000; i++ {
		b.WriteString(strings.Repeat("x", 100))
		b.WriteByte('\n')
	}
	b.WriteString("\n00:00:03.000 --> 00:00:04.000\nsurvivor\n")
	res := ParseWebVTT([]byte(b.String()), TrackSubtitles, "big.vtt", "dig")
	if res.Bad != 1 || res.First().Kind != diag.KindInvalidLength {
		t.Fatalf("bad=%d first=%v", res.Bad, res.First())
	}
	if len(res.Events) != 1 || res.Events[0].Text != "survivor" {
		t.Fatalf("survivor missing: %+v", res.Events)
	}
}

func TestDeterministicKeys(t *testing.T) {
	a := ParseWebVTT([]byte(sampleVTT), TrackSubtitles, "in/subs.vtt", "dig")
	b := ParseWebVTT([]byte(sampleVTT), TrackSubtitles, "in/subs.vtt", "dig")
	for i := range a.Events {
		if a.Events[i].Key != b.Events[i].Key {
			t.Fatalf("key %d not deterministic", i)
		}
	}
	other := ParseWebVTT([]byte(sampleVTT), TrackSubtitles, "in/subs.vtt", "dig2")
	if a.Events[0].Key == other.Events[0].Key {
		t.Fatal("digest not bound into key")
	}
}
