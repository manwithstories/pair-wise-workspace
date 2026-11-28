package metadata

import "testing"

func TestParseVTTCues(t *testing.T) {
	payload := "WEBVTT\n\n" +
		"cue-1\n00:00:01.000 --> 00:00:02.500 align:start\nhello\nworld\n\n" +
		"00:01:00.250 --> 00:01:01.000\nsecond"
	cues, err := ParseVTT(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(cues) != 2 {
		t.Fatalf("cues = %d", len(cues))
	}
	if cues[0].Start != 90000 || cues[0].End != 225000 {
		t.Fatalf("cue0 timing = %d..%d", cues[0].Start, cues[0].End)
	}
	if cues[0].Text != "hello\nworld" {
		t.Fatalf("cue0 text = %q", cues[0].Text)
	}
	if cues[1].Start != 5422500 { // 60.25 s * 90000
		t.Fatalf("cue1 start = %d", cues[1].Start)
	}
}

func TestParseVTTMinuteClock(t *testing.T) {
	cues, err := ParseVTT("01:02.000 --> 01:03.500\nx")
	if err != nil {
		t.Fatal(err)
	}
	// 62 s and 63.5 s.
	if cues[0].Start != 62*90000 || cues[0].End != 63500*90 {
		t.Fatalf("timing = %d..%d", cues[0].Start, cues[0].End)
	}
}

func TestParseVTTRejectsGarbage(t *testing.T) {
	if _, err := ParseVTT("no timing here at all"); err == nil {
		t.Fatal("expected ErrBadCue")
	}
	if _, err := ParseVTT("00:00:05.000 --> 00:00:01.000\nbackwards"); err == nil {
		t.Fatal("expected error for inverted cue")
	}
}

func TestParseChapterFlagsCues(t *testing.T) {
	cues, err := ParseChapter("00:00:00.000 --> 00:00:10.000\nIntro")
	if err != nil {
		t.Fatal(err)
	}
	if !cues[0].IsChapter || cues[0].Text != "Intro" {
		t.Fatalf("chapter cue wrong: %+v", cues[0])
	}
}
