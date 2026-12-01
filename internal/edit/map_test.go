package edit

import (
	"testing"

	"mediad/internal/manifest"
)

func TestPlanHandlesEmptyAndMissingAudio(t *testing.T) {
	m := &manifest.Manifest{
		Target: manifest.Target{SampleRate: 48000, Channels: 2},
		Sources: []manifest.Source{{
			ID: "s1", Path: "a.mpx", Timebase: [2]int64{1, 48000}, StartPts: 0,
			Streams: []manifest.StreamBinding{
				{StreamID: "a0", MPXIndex: 1, Role: "audio", Channels: 1, SampleRate: 48000},
			},
		}},
		Edits: []manifest.Edit{
			{ID: "e1", SourceID: "s1", StreamID: "a0", StartPts: 0, Duration: 48000},
			{ID: "e2", SourceID: "", StartPts: 0, Duration: 24000}, // empty
			{ID: "e3", SourceID: "s1", StreamID: "a0", StartPts: 0, Duration: 12000},
		},
	}
	infos := map[string]SourceInfo{
		"s1": {AbsPath: "a.mpx", AudioMPXIndex: 1, HasAudio: true,
			Channels: 1, SampleRate: 48000, Timebase: [2]int64{1, 48000}},
	}
	plan, err := Plan(m, infos)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 3 {
		t.Fatalf("plan len %d", len(plan))
	}
	if !plan[1].Empty {
		t.Fatal("e2 must be an empty edit")
	}
	// Gapless placement: starts at 0, 48000, 72000.
	if plan[0].OutStart != 0 || plan[1].OutStart != 48000 || plan[2].OutStart != 72000 {
		t.Fatalf("non-gapless starts: %d %d %d", plan[0].OutStart, plan[1].OutStart, plan[2].OutStart)
	}
	if got := TotalOutputSamples(plan); got != 84000 {
		t.Fatalf("total %d want 84000", got)
	}
}

func TestPlanMissingAudioMarkedSilent(t *testing.T) {
	m := &manifest.Manifest{
		Target: manifest.Target{SampleRate: 48000, Channels: 2},
		Sources: []manifest.Source{{
			ID: "v", Path: "v.mpx", Timebase: [2]int64{1, 25},
		}},
		Edits: []manifest.Edit{
			{ID: "e1", SourceID: "v", StreamID: "a0", StartPts: 0, Duration: 25},
		},
	}
	infos := map[string]SourceInfo{
		"v": {AbsPath: "v.mpx", HasAudio: false, BindingOptional: true,
			Timebase: [2]int64{1, 25}},
	}
	plan, err := Plan(m, infos)
	if err != nil {
		t.Fatal(err)
	}
	if !plan[0].MissingAudio {
		t.Fatal("video-only source must mark missing audio")
	}
}

func TestPlanRejectsUnknownSource(t *testing.T) {
	m := &manifest.Manifest{
		Target:  manifest.Target{SampleRate: 48000, Channels: 2},
		Sources: []manifest.Source{},
		Edits:   []manifest.Edit{{ID: "e1", SourceID: "ghost", Duration: 10}},
	}
	if _, err := Plan(m, map[string]SourceInfo{}); err == nil {
		t.Fatal("expected error for unknown edit source")
	}
}
