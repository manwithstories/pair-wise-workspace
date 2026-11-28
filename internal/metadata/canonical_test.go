package metadata

import (
	"testing"

	"archive/internal/model"
)

func track(obs map[string][]model.Observation) *model.TrackRecord {
	return &model.TrackRecord{
		AssetID: "a", StreamIndex: 0, MediaType: model.MediaVideo,
		RotationObs: obs["rot"], CropObs: obs["crop"], ColorObs: obs["col"],
	}
}

func conflicts(errs []model.ErrorRecord) int {
	n := 0
	for _, e := range errs {
		if e.Code == model.ErrMetaConflict {
			n++
		}
	}
	return n
}

func TestDisplayMatrixBeatsRotateTag(t *testing.T) {
	tr := track(map[string][]model.Observation{
		"rot": {
			{Source: model.SrcRotateTag, Value: "45"},
			{Source: model.SrcDisplayMatrix, Value: "90"},
		},
	})
	errs := Canonicalize(tr)
	if tr.CanonicalRotation != "90" {
		t.Fatalf("canonical rotation = %q, want 90", tr.CanonicalRotation)
	}
	if conflicts(errs) != 1 {
		t.Fatalf("conflicts = %d, want 1", conflicts(errs))
	}
	// Raw observations preserved with sources.
	if len(tr.RotationObs) != 2 || tr.RotationObs[0].Source != model.SrcRotateTag {
		t.Fatal("raw rotation observations not preserved")
	}
	if !errs[0].Recoverable {
		t.Fatal("metadata conflict must be recoverable")
	}
}

func TestAgreeingSourcesDoNotConflict(t *testing.T) {
	tr := track(map[string][]model.Observation{
		"rot": {
			{Source: model.SrcDisplayMatrix, Value: "90"},
			{Source: model.SrcRotateTag, Value: "90.0"},
		},
	})
	if errs := Canonicalize(tr); conflicts(errs) != 0 {
		t.Fatalf("agreeing sources produced %d conflicts", conflicts(errs))
	}
}

func TestClapBeatsCodedSize(t *testing.T) {
	tr := track(map[string][]model.Observation{
		"crop": {
			{Source: model.SrcCodedSize, Value: "1920x1088"},
			{Source: model.SrcClap, Value: "1920x1080"},
		},
	})
	errs := Canonicalize(tr)
	if tr.CanonicalCrop != "1920x1080" {
		t.Fatalf("canonical crop = %q", tr.CanonicalCrop)
	}
	if conflicts(errs) != 1 {
		t.Fatalf("conflicts = %d, want 1", conflicts(errs))
	}
}

func TestCodecColorBeatsTag(t *testing.T) {
	tr := track(map[string][]model.Observation{
		"col": {
			{Source: model.SrcColorTag, Value: "bt2020/-/-"},
			{Source: model.SrcCodecColor, Value: "bt709/bt709/bt709"},
		},
	})
	errs := Canonicalize(tr)
	if tr.CanonicalColor != "bt709/bt709/bt709" {
		t.Fatalf("canonical colour = %q", tr.CanonicalColor)
	}
	if conflicts(errs) != 1 {
		t.Fatalf("conflicts = %d, want 1", conflicts(errs))
	}
}

func TestUnspecifiedColorFieldsNeverConflict(t *testing.T) {
	tr := track(map[string][]model.Observation{
		"col": {
			{Source: model.SrcCodecColor, Value: "bt709/-/-"},
			{Source: model.SrcColorTag, Value: "-/bt709/-"},
		},
	})
	if errs := Canonicalize(tr); conflicts(errs) != 0 {
		t.Fatalf("wildcard fields produced %d conflicts", conflicts(errs))
	}
}

func TestNoObservations(t *testing.T) {
	tr := track(nil)
	if errs := Canonicalize(tr); len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if tr.CanonicalRotation != "" || tr.CanonicalCrop != "" || tr.CanonicalColor != "" {
		t.Fatal("canonical values must stay empty without observations")
	}
}
