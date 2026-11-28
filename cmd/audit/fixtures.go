package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/subtitle"
)

// fixtureSet names every generated sample. Corrupted samples are produced
// alongside valid ones so selftest can replay each failure mode.
type fixtureSet struct {
	Eng       string
	Chi       string
	Note      string
	Bad       string
	BadDrop   string
	Replace   string
	Slow      string
	Truncated string
	Root      string
}

// fixtureDuration is the media span every sample is authored against: a
// two-minute broadcast segment would be too large for a terminal demo, so
// the delivered timeline is 12 seconds, which yields a few hundred frames
// at every supported rate.
const fixtureDurationSeconds = 12

// generateFixtures writes the deterministic sample set into dir. Cue
// coordinates are wall-clock seconds, so the same text drives every rate;
// only the frame grid differs. The English track's final cue starts before
// the limit and ends past it, exercising tail truncation without tripping
// the beyond-limit rejection.
func generateFixtures(dir string, rate clock.FrameRate) (fixtureSet, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fixtureSet{}, err
	}
	fs := fixtureSet{
		Eng:       filepath.Join(dir, "eng.srt"),
		Chi:       filepath.Join(dir, "chi.vtt"),
		Note:      filepath.Join(dir, "note.vtt"),
		Bad:       filepath.Join(dir, "case-reversed.srt"),
		BadDrop:   filepath.Join(dir, "case-bad-drop.vtt"),
		Replace:   filepath.Join(dir, "case-replaced.srt"),
		Slow:      filepath.Join(dir, "case-slow.srt"),
		Truncated: filepath.Join(dir, "case-truncated.vtt"),
		Root:      dir,
	}
	files := []struct {
		path string
		body string
	}{
		{fs.Eng, engTrack()},
		{fs.Chi, chiTrack()},
		{fs.Note, noteTrack()},
		{fs.Bad, reversedCue()},
		{fs.BadDrop, badDropCue()},
		{fs.Replace, replaceV1()},
		{fs.Slow, slowConsumer()},
		{fs.Truncated, truncatedVTT()},
	}
	for _, f := range files {
		if err := os.WriteFile(f.path, []byte(f.body), 0o644); err != nil {
			return fixtureSet{}, err
		}
	}
	return fs, nil
}

// engTrack is an English SRT whose last cue crosses the 12 s limit.
func engTrack() string {
	var b strings.Builder
	for i := 0; i < 11; i++ {
		start := i + 1
		end := start + 2
		fmt.Fprintf(&b, "%d\n%s --> %s\nline %02d english\n\n", i+1,
			srtStamp(start, 0), srtStamp(end, 500), i+1)
	}
	fmt.Fprintf(&b, "12\n%s --> %s\ntail cue beyond limit\n\n",
		srtStamp(11, 600), srtStamp(14, 0))
	return b.String()
}

// chiTrack is a WebVTT overlay sharing a start instant with every third
// English cue, so compose-time priority decides which renders lower.
func chiTrack() string {
	var b strings.Builder
	b.WriteString("WEBVTT - delivery overlay\n\nNOTE generated sample, do not hand edit\n\n")
	for i := 0; i < 11; i += 3 {
		start := i + 1
		fmt.Fprintf(&b, "%s --> %s\noverlay %02d\n\n", vttStamp(start, 0), vttStamp(start+3, 0), i+1)
	}
	return b.String()
}

// noteTrack layers four simultaneous multi-line notes over the main dialogue.
// Stacked with the dialogue cues they overflow the 360-pixel canvas, which
// the delivery reports as exact clip pixels rather than silently dropping.
func noteTrack() string {
	var b strings.Builder
	b.WriteString("WEBVTT - compliance notes\n\n")
	for n := 0; n < 4; n++ {
		fmt.Fprintf(&b, "NOTE note %d\n\n%s --> %s\nnote %02d line one\nnote %02d line two\nnote %02d line three\nnote %02d line four\n\n",
			n+1, vttStamp(5, 0), vttStamp(6+n*2, 0), n+1, n+1, n+1, n+1)
	}
	return b.String()
}

func srtStamp(sec int, ms int) string {
	return fmt.Sprintf("%02d:%02d:%02d,%03d", 0, sec/60, sec%60, ms)
}

func vttStamp(sec int, ms int) string {
	return fmt.Sprintf("%02d:%02d:%02d.%03d", 0, sec/60, sec%60, ms)
}

func reversedCue() string {
	return "1\n00:00:08,000 --> 00:00:03,000\nreversed span\n\n2\n00:00:10,000 --> 00:00:12,000\nok\n"
}

func badDropCue() string {
	return "WEBVTT\n\n01:00:00;00 --> 01:00:01;00\nillegal drop label\n"
}

func truncatedVTT() string {
	return "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nfirst cue\n\nstray-identifier-cut-off"
}

func replaceV1() string {
	return "1\n00:00:00,000 --> 00:00:02,000\noriginal vendor copy\n"
}

func slowConsumer() string {
	var b strings.Builder
	for i := 0; i < fixtureDurationSeconds; i++ {
		fmt.Fprintf(&b, "%d\n%s --> %s\nburst %02d\n\n", i+1,
			srtStamp(i, 0), srtStamp(i, 800), i+1)
	}
	return b.String()
}

func runFixtures(args []string) int {
	fs := newFlags("fixtures")
	out := fs.String("out", "/tmp/pairflow-fixtures", "fixture output directory")
	rateText := fs.String("fps", "25", "declared frame rate")
	if err := fs.Parse(args); err != nil {
		return exitInputError
	}
	if _, err := clock.ParseRate(*rateText); err != nil {
		fmt.Fprintf(os.Stderr, "fixtures: %v\n", err)
		return exitInputError
	}
	set, err := generateFixtures(*out, clock.Rate25)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fixtures: %v\n", err)
		return exitInputError
	}
	fmt.Printf("fixtures_dir=%s\n", set.Root)
	fmt.Printf("eng=%s\n", filepath.Base(set.Eng))
	fmt.Printf("chi=%s\n", filepath.Base(set.Chi))
	fmt.Printf("note=%s\n", filepath.Base(set.Note))
	fmt.Printf("bad_reversed=%s\n", filepath.Base(set.Bad))
	fmt.Printf("bad_drop=%s\n", filepath.Base(set.BadDrop))
	fmt.Printf("truncated=%s\n", filepath.Base(set.Truncated))
	fmt.Printf("replace=%s\n", filepath.Base(set.Replace))
	fmt.Printf("slow=%s\n", filepath.Base(set.Slow))
	return exitOK
}

// isIntegrityError reports whether an error belongs to the input/integrity
// class that maps to exit code 2.
func isIntegrityError(err error) bool {
	fe, ok := fault.As(err)
	if !ok {
		return true
	}
	switch fe.Stage {
	case fault.StageParse, fault.StageCompose, fault.StageCache,
		fault.StageCheckpoint, fault.StageManifest, fault.StageResume:
		return true
	}
	return false
}

// loadTrack reads and parses one subtitle source with the shared options.
func loadTrack(path, track string, rate clock.FrameRate) ([]subtitle.Cue, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fault.New(fault.StageParse, "E_SOURCE_READ", filepath.Base(path), 0,
			track, "read source: %v", err)
	}
	cues, err := subtitle.Parse(raw, subtitle.ParseOptions{
		Source: filepath.Base(path), Track: track, Rate: rate,
	})
	if err != nil {
		return nil, raw, err
	}
	return cues, raw, nil
}
