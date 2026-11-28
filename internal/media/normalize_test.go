package media

import "testing"

func TestNormalizePrecedenceAndConflicts(t *testing.T) {
	tm := TrackMeta{
		Index: 0, MediaType: "video", Width: 100, Height: 80,
		Rotation: []Scalar[int]{
			{Value: 180, Origin: OriginContainer},
			{Value: 90, Origin: OriginTrack},
			{Value: 0, Origin: OriginInferred},
		},
		Crop: []Scalar[Crop]{
			{Value: Crop{X: 10, Y: 10, Width: 50, Height: 40}, Origin: OriginTrack},
			{Value: Crop{X: 0, Y: 0, Width: 100, Height: 80}, Origin: OriginInferred},
		},
		Color: []Scalar[ColorDesc]{
			{Value: ColorDesc{Primaries: "bt2020"}, Origin: OriginTrack},
			{Value: ColorDesc{Primaries: "bt709"}, Origin: OriginContainer},
		},
	}
	norm, err := NormalizeTrack(tm, DefaultNormalizeConfig())
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if norm.Rotation != 90 {
		t.Errorf("rotation winner = %d, want track-level 90", norm.Rotation)
	}
	if norm.Crop.Width != 50 {
		t.Errorf("crop winner = %s, want track-level crop", norm.Crop)
	}
	if norm.Color.Primaries != "bt2020" {
		t.Errorf("color winner = %s, want bt2020", norm.Color.Primaries)
	}
	// Rotation 90 swaps presentation width/height of the cropped region.
	if norm.Width != 40 || norm.Height != 50 {
		t.Errorf("presentation geometry = %dx%d, want 40x50", norm.Width, norm.Height)
	}
	fields := map[string]ConflictRecord{}
	for _, c := range norm.Conflicts {
		fields[c.Field] = c
	}
	for _, f := range []string{"rotation", "crop", "color"} {
		rec, ok := fields[f]
		if !ok {
			t.Errorf("expected conflict record for %s", f)
			continue
		}
		if rec.Winner != "track" {
			t.Errorf("%s winner origin = %q, want track", f, rec.Winner)
		}
	}
}

func TestNormalizeInferredFallback(t *testing.T) {
	tm := TrackMeta{Index: 1, MediaType: "video", Width: 64, Height: 48}
	norm, err := NormalizeTrack(tm, DefaultNormalizeConfig())
	if err != nil {
		t.Fatal(err)
	}
	if norm.Rotation != 0 {
		t.Errorf("inferred rotation = %d, want 0", norm.Rotation)
	}
	if norm.Crop.Width != 64 || norm.Crop.Height != 48 {
		t.Errorf("inferred crop = %s, want full frame", norm.Crop)
	}
	if norm.Color.Primaries != "unspecified" {
		t.Errorf("inferred color = %s, want unspecified", norm.Color.Primaries)
	}
	if len(norm.Conflicts) != 0 {
		t.Errorf("single-origin fields must not report conflicts: %+v", norm.Conflicts)
	}
}

func TestNormalizeInvalidCrop(t *testing.T) {
	tm := TrackMeta{
		Index: 2, MediaType: "video", Width: 64, Height: 48,
		Crop: []Scalar[Crop]{
			{Value: Crop{X: 10, Y: 10, Width: 80, Height: 40}, Origin: OriginTrack},
			{Value: Crop{X: 0, Y: 0, Width: 64, Height: 48}, Origin: OriginInferred},
		},
	}
	_, err := NormalizeTrack(tm, DefaultNormalizeConfig())
	if err == nil {
		t.Fatal("expected invalid crop error")
	}
	se, ok := AsError(err)
	if !ok || se.Kind != KindInvalidCrop || se.Track != 2 {
		t.Fatalf("error missing provenance: %+v", err)
	}
}

func TestNormalizeAudioHasNoPresentationFields(t *testing.T) {
	tm := TrackMeta{Index: 3, MediaType: "audio", SampleRate: 48000, Channels: 2}
	norm, err := NormalizeTrack(tm, DefaultNormalizeConfig())
	if err != nil {
		t.Fatal(err)
	}
	if norm.Rotation != 0 || norm.Crop != (Crop{}) {
		t.Errorf("audio track must not carry video presentation fields: %+v", norm)
	}
}
