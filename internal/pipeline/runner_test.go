package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"metaflow/internal/index"
	"metaflow/internal/manifest"
)

// buildFixture writes a small raw fixture with two tracks.
func buildFixture(t *testing.T, cueCount int) *manifest.File {
	t.Helper()
	dir := t.TempDir()
	var cues strings.Builder
	cues.WriteString("WEBVTT\n\n")
	for i := 0; i < cueCount; i++ {
		fmt.Fprintf(&cues, "00:%02d:%02d.%03d --> 00:%02d:%02d.%03d\nline %d\n\n",
			i/60, i%60, 0, i/60, i%60, 400, i)
	}
	writeFile(t, dir, "cues.vtt", cues.String())
	writeFile(t, dir, "chapters.jsonl",
		"{\"start_tick\":1000,\"end_tick\":2000,\"title\":\"a\"}\n"+
			"{\"start_tick\":4000,\"end_tick\":5000,\"title\":\"b\"}\n")
	writeFile(t, dir, "manifest.json", `{
  "version": 1,
  "program_timescale": 1000,
  "tracks": [
    {"track_id":1,"type":"webvtt","path":"cues.vtt","timescale":1000,
     "anchors":[{"source_tick":0,"program_tick":0},{"source_tick":3600000,"program_tick":3600200}]},
    {"track_id":2,"type":"chapters_jsonl","path":"chapters.jsonl","timescale":1000,
     "anchors":[{"source_tick":0,"program_tick":50},{"source_tick":5000,"program_tick":5050}]}
  ]
}`)
	f, err := manifest.Load(dir + "/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(dir+"/"+name, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunEndToEnd(t *testing.T) {
	f := buildFixture(t, 2)
	work := t.TempDir()
	w, err := index.NewWriter(work)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(context.Background(), f, w, Options{Queue: 2, MaxMemoryMiB: 64})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Indexed != 4 || res.Interrupted {
		t.Fatalf("res=%+v", res)
	}
	r, err := index.Open(work)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	// cue at 1s maps to 1s + 55.5ms drift; chapter at 1s maps to 1.05s.
	got, err := r.Range(1_000_000_000, 1_100_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d events: %+v", len(got), got)
	}
	want1 := f.Inputs[1]
	want2 := f.Inputs[2]
	seen := map[int]bool{}
	for _, ev := range got {
		got := fmt.Sprintf("%x", ev.SourceDigest[:])
		if got != want1 && got != want2 {
			t.Fatalf("digest %s not an input digest", got)
		}
		seen[ev.TrackID] = true
	}
	if !seen[1] || !seen[2] {
		t.Fatalf("expected events from both tracks, got %v", seen)
	}
}

func TestRunRejectsRegressingAnchorBeforePublishing(t *testing.T) {
	f := buildFixture(t, 2)
	f.Manifest.Tracks[1].Anchors[1].ProgramTick = 0 // regress
	work := t.TempDir()
	w, _ := index.NewWriter(work)
	res, err := Run(context.Background(), f, w, Options{Queue: 2})
	if err == nil {
		t.Fatal("expected rejection error")
	}
	if len(res.Rejected) != 1 {
		t.Fatalf("rejected=%v", res.Rejected)
	}
	// Rejection happens before Run, so nothing was ever handed to the writer.
	if w.Count() != 0 {
		t.Fatalf("rejected run published %d events", w.Count())
	}
}

func TestRunInterruptThenResumeIsIdempotent(t *testing.T) {
	f := buildFixture(t, 600) // 600 cues + 2 chapters = 602 events, 3 pages
	work := t.TempDir()
	w, _ := index.NewWriter(work)
	res, err := Run(context.Background(), f, w, Options{Queue: 1, InterruptAfterPage: 1})
	if !errors.Is(err, ErrInterrupted) {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	pages := w.Pages()
	if len(pages) != 1 {
		t.Fatalf("pages=%d", len(pages))
	}

	// Resume: replay from the start, skipping confirmed events by offset.
	w2, err := index.Reopen(work, pages)
	if err != nil {
		t.Fatal(err)
	}
	skip, err := ConfirmedKeys(work, pages)
	if err != nil {
		t.Fatal(err)
	}
	res2, err := Run(context.Background(), f, w2, Options{Queue: 1, StartPage: len(pages), Skip: skip})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if res2.Indexed == 0 || res2.Replayed != 256 {
		t.Fatalf("resume res=%+v", res2)
	}
	r, _ := index.Open(work)
	defer r.Close()
	if r.Count() != 602 {
		t.Fatalf("final count=%d", r.Count())
	}
}
