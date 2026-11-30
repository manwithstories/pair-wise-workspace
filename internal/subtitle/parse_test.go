package subtitle

import (
	"errors"
	"strings"
	"testing"
	"time"

	"mediad/internal/clock"
)

const goodSRT = `1
00:00:01,000 --> 00:00:03,500
Hello studio

2
00:00:04,000 --> 00:00:06,000
Second cue
over two lines

3
00:00:07,250 --> 00:00:08,000
Third
`

const goodVTT = `WEBVTT

00:00:01.000 --> 00:00:03.500
Hello studio

00:00:04.000 --> 00:00:06.000
Second cue
over two lines
`

func TestParseSRT(t *testing.T) {
	cues, f, err := Parse("clip.srt", []byte(goodSRT))
	if err != nil {
		t.Fatal(err)
	}
	if f != FormatSRT {
		t.Fatalf("format = %v", f)
	}
	if len(cues) != 3 {
		t.Fatalf("cues = %d", len(cues))
	}
	if cues[0].Start != time.Second || cues[0].End != 3500*time.Millisecond {
		t.Fatalf("cue0 bounds %v-%v", cues[0].Start, cues[0].End)
	}
	if cues[0].Line != 2 {
		t.Fatalf("cue0 line = %d, want 2", cues[0].Line)
	}
	if cues[1].Text != "Second cue\nover two lines" {
		t.Fatalf("cue1 text = %q", cues[1].Text)
	}
	if cues[0].Index != 1 || cues[2].Index != 3 {
		t.Fatalf("indices %d %d", cues[0].Index, cues[2].Index)
	}
}

func TestParseWebVTT(t *testing.T) {
	cues, f, err := Parse("clip.vtt", []byte(goodVTT))
	if err != nil {
		t.Fatal(err)
	}
	if f != FormatWebVTT {
		t.Fatalf("format = %v", f)
	}
	if len(cues) != 2 {
		t.Fatalf("cues = %d", len(cues))
	}
	if cues[0].Start != time.Second {
		t.Fatalf("start %v", cues[0].Start)
	}
	if cues[0].Line != 3 {
		t.Fatalf("line = %d, want 3", cues[0].Line)
	}
}

func TestDetectByContent(t *testing.T) {
	if f := Detect("mystery", []byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nx\n")); f != FormatWebVTT {
		t.Fatalf("detect = %v", f)
	}
	if f := Detect("mystery", []byte(goodSRT)); f != FormatSRT {
		t.Fatalf("detect = %v", f)
	}
}

func TestNegativeDurationRejected(t *testing.T) {
	src := "1\n00:00:05,000 --> 00:00:02,000\nbad\n"
	_, _, err := Parse("neg.srt", []byte(src))
	var pe *ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("want ParseError, got %v", err)
	}
	if pe.File != "neg.srt" || pe.Line != 2 {
		t.Fatalf("error location %+v", pe)
	}
	if !strings.Contains(pe.Msg, "negative") {
		t.Fatalf("msg = %q", pe.Msg)
	}
}

func TestOverlapRejected(t *testing.T) {
	src := `1
00:00:01,000 --> 00:00:05,000
first

2
00:00:04,000 --> 00:00:06,000
overlap
`
	_, _, err := Parse("overlap.srt", []byte(src))
	var pe *ParseError
	if !errors.As(err, &pe) || pe.Line != 6 {
		t.Fatalf("want line 6 overlap error, got %v", err)
	}
}

func TestDuplicateIndexRejected(t *testing.T) {
	src := `1
00:00:01,000 --> 00:00:02,000
a

1
00:00:03,000 --> 00:00:04,000
b
`
	_, _, err := Parse("dup.srt", []byte(src))
	var pe *ParseError
	if !errors.As(err, &pe) || !strings.Contains(pe.Msg, "duplicate cue index 1") {
		t.Fatalf("want duplicate index error, got %v", err)
	}
	if pe.Line != 6 {
		t.Fatalf("line = %d", pe.Line)
	}
}

func TestDescendingIndexRejected(t *testing.T) {
	src := `2
00:00:01,000 --> 00:00:02,000
a

1
00:00:03,000 --> 00:00:04,000
b
`
	_, _, err := Parse("desc.srt", []byte(src))
	if err == nil || !strings.Contains(err.Error(), "not strictly after") {
		t.Fatalf("want index order error, got %v", err)
	}
}

func TestInvalidUTF8Rejected(t *testing.T) {
	src := []byte("1\n00:00:01,000 --> 00:00:02,000\nbad \xff bytes\n")
	_, _, err := Parse("enc.srt", src)
	var pe *ParseError
	if !errors.As(err, &pe) || pe.Line != 3 {
		t.Fatalf("want line 3 encoding error, got %v", err)
	}
	if !strings.Contains(pe.Msg, "UTF-8") {
		t.Fatalf("msg = %q", pe.Msg)
	}
}

func TestUTF16Rejected(t *testing.T) {
	src := []byte{0xff, 0xfe, '1', 0, '\n', 0}
	_, _, err := Parse("wide.srt", src)
	if err == nil || !strings.Contains(err.Error(), "UTF-16") {
		t.Fatalf("want UTF-16 rejection, got %v", err)
	}
}

func TestBadWebVTTRejected(t *testing.T) {
	src := "WEBVTT\n\n00:00:01.000 --> nonsense\nbad\n"
	_, _, err := Parse("bad.vtt", []byte(src))
	if err == nil {
		t.Fatal("expected parse error")
	}
	var pe *ParseError
	if !errors.As(err, &pe) || pe.Line != 3 {
		t.Fatalf("want line 3 error, got %v", err)
	}
}

func TestEmptyFileRejected(t *testing.T) {
	_, _, err := Parse("empty.srt", []byte("1\n"))
	if !errors.Is(err, ErrEmptyFile) && (err == nil || !strings.Contains(err.Error(), "no cues")) {
		t.Fatalf("want empty error, got %v", err)
	}
}

func TestTickConversion(t *testing.T) {
	if got := Ticks(20 * time.Millisecond); got != 1800 {
		t.Fatalf("20ms ticks = %d", got)
	}
	if got := FromTicks(1800); got != 20*time.Millisecond {
		t.Fatalf("ticks->dur = %v", got)
	}
	b := clock.NewBase(clock.Rate2997)
	at, err := SnapToFrame(Ticks(1000*time.Millisecond)+10, b)
	if err > b.TicksForFrames(1)/2 {
		t.Fatalf("snap error %d too large", err)
	}
	if b.FramesForTicks(at) == 0 {
		t.Fatal("snap produced frame 0")
	}
}

func TestShift(t *testing.T) {
	cues, _, _ := Parse("clip.srt", []byte(goodSRT))
	shifted := Shift(cues, 500*time.Millisecond)
	if shifted[0].Start != cues[0].Start+500*time.Millisecond {
		t.Fatalf("shift failed: %v", shifted[0].Start)
	}
	if cues[0].Start != time.Second {
		t.Fatal("Shift mutated input")
	}
}
