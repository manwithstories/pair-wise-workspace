package manifest

import (
	"path/filepath"
	"testing"

	"bcast/internal/fault"
)

func TestWriteLoadRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.json")
	in := &Manifest{
		Version: 1, ContentKey: "abc",
		Tracks: []Track{
			{ID: 0, Kind: "video", Codec: "h264", TimeBase: "1/90000", DurationUs: 4_000_000},
			{ID: 1, Kind: "audio", Codec: "aac", TimeBase: "1/90000", DurationUs: 3_553_333, Samples: 170560},
		},
		DurationUs: 4_042_666, TargetKbps: 1600, ActualKbps: 1600.0,
		LUFSI: -23.01, TruePeakDBTP: -21.5,
	}
	if err := Write(p, in); err != nil {
		t.Fatal(err)
	}
	out, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if out.ContentKey != "abc" || len(out.Tracks) != 2 || out.Tracks[1].Samples != 170560 {
		t.Fatalf("round trip mismatch: %+v", out)
	}
}

func TestCompareMeasuresMaxError(t *testing.T) {
	want := &Manifest{Tracks: []Track{
		{ID: 0, Kind: "video", Codec: "h264", DurationUs: 4_000_000},
		{ID: 1, Kind: "audio", Codec: "aac", DurationUs: 3_553_333},
	}}
	got := &Manifest{Tracks: []Track{
		{ID: 0, Kind: "video", Codec: "h264", DurationUs: 4_000_000},
		{ID: 1, Kind: "audio", Codec: "aac", DurationUs: 3_553_313}, // 20 us off
	}}
	maxErr, mismatches := Compare(want, got)
	if maxErr != 20 || len(mismatches) != 0 {
		t.Fatalf("maxErr=%d mismatches=%v", maxErr, mismatches)
	}
	// Codec drift must be reported.
	got.Tracks[0].Codec = "vp9"
	if _, mismatches := Compare(want, got); len(mismatches) != 1 {
		t.Fatalf("mismatches=%v", mismatches)
	}
	// Missing track must be reported.
	got.Tracks = got.Tracks[:1]
	if _, mismatches := Compare(want, got); len(mismatches) == 0 {
		t.Fatal("missing track not reported")
	}
}

func TestLoadRejectsGarbage(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.json")
	if err := Write(p, &Manifest{}); err != nil {
		t.Fatal(err)
	}
	if err := Write(p+"x", &Manifest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p + ".missing"); !fault.Is(err, fault.KindIO) {
		t.Fatalf("want io fault, got %v", err)
	}
}
