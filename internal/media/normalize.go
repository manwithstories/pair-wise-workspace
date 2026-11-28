package media

import (
	"fmt"
	"sort"
)

// NormalizeConfig parameterizes metadata adjudication.
type NormalizeConfig struct {
	// DefaultCropIsFullFrame reports an inferred full-frame crop candidate.
	DefaultCropIsFullFrame bool
}

// DefaultNormalizeConfig returns the production defaults.
func DefaultNormalizeConfig() NormalizeConfig { return NormalizeConfig{DefaultCropIsFullFrame: true} }

// NormalizeTrack adjudicates one track's competing metadata declarations.
// Precedence is always: track declaration > container declaration >
// inferred value. Every field with two or more distinct values records a
// Conflict so the losing origins stay auditable.
func NormalizeTrack(tm TrackMeta, cfg NormalizeConfig) (*Normalization, error) {
	out := &Normalization{TrackIndex: tm.Index}
	if tm.MediaType != "video" {
		// Audio tracks have no rotation/crop/color presentation fields.
		return out, nil
	}

	// Inferred candidates are derived from container geometry, never from
	// another declaration, so the precedence chain stays well-founded.
	rotCands := withInferredRotation(tm)
	cropCands := withInferredCrop(tm, cfg)
	colorCands := withInferredColor(tm)

	rot, conflict, err := adjudicateInt("rotation", rotCands)
	if err != nil {
		return nil, err
	}
	out.Rotation = rot
	if conflict != nil {
		out.Conflicts = append(out.Conflicts, *conflict)
	}

	crop, cConflict := adjudicateCrop("crop", cropCands)
	if err := validateCrop(crop, tm.Width, tm.Height, tm); err != nil {
		return nil, err
	}
	out.Crop = crop
	if cConflict != nil {
		out.Conflicts = append(out.Conflicts, *cConflict)
	}

	color, colConflict := adjudicateColor("color", colorCands)
	out.Color = color
	if colConflict != nil {
		out.Conflicts = append(out.Conflicts, *colConflict)
	}

	// Presentation geometry after crop and 90-degree rotation.
	w := crop.Width
	h := crop.Height
	if rot == 90 || rot == 270 {
		w, h = h, w
	}
	out.Width = w
	out.Height = h
	return out, nil
}

// withInferredRotation guarantees an inferred identity candidate exists.
func withInferredRotation(tm TrackMeta) []Scalar[int] {
	cands := append([]Scalar[int](nil), tm.Rotation...)
	if !hasOrigin(cands, OriginInferred) {
		cands = append(cands, Scalar[int]{Value: 0, Origin: OriginInferred})
	}
	return cands
}

// withInferredCrop adds the full-frame crop derived from coded geometry.
func withInferredCrop(tm TrackMeta, cfg NormalizeConfig) []Scalar[Crop] {
	cands := append([]Scalar[Crop](nil), tm.Crop...)
	if cfg.DefaultCropIsFullFrame && !hasOriginCrop(cands, OriginInferred) {
		cands = append(cands, Scalar[Crop]{
			Value:  Crop{X: 0, Y: 0, Width: tm.Width, Height: tm.Height},
			Origin: OriginInferred,
		})
	}
	return cands
}

// withInferredColor supplies an unspecified inferred color only when no
// declaration of any origin exists.
func withInferredColor(tm TrackMeta) []Scalar[ColorDesc] {
	cands := append([]Scalar[ColorDesc](nil), tm.Color...)
	if len(cands) == 0 {
		cands = append(cands, Scalar[ColorDesc]{
			Value:  ColorDesc{Primaries: "unspecified", Transfer: "unspecified", Space: "unspecified", Range: "unspecified"},
			Origin: OriginInferred,
		})
	}
	return cands
}

// adjudicateInt selects the highest-precedence candidate and flags distinct
// competing values as a conflict.
func adjudicateInt(field string, cands []Scalar[int]) (int, *ConflictRecord, error) {
	if len(cands) == 0 {
		return 0, nil, NewError(StageNormalize, KindArgument, "no candidates for "+field)
	}
	sorted := sortScalars(cands)
	winner := sorted[0]
	distinct := map[int]bool{}
	for _, c := range sorted {
		distinct[c.Value] = true
	}
	var rec *ConflictRecord
	if len(distinct) > 1 {
		rec = makeRecord(field, sorted)
	}
	return winner.Value, rec, nil
}

func adjudicateCrop(field string, cands []Scalar[Crop]) (Crop, *ConflictRecord) {
	if len(cands) == 0 {
		return Crop{}, nil
	}
	sorted := sortScalars(cands)
	winner := sorted[0]
	distinct := map[Crop]bool{}
	for _, c := range sorted {
		distinct[c.Value] = true
	}
	var rec *ConflictRecord
	if len(distinct) > 1 {
		rec = makeRecord(field, sorted)
	}
	return winner.Value, rec
}

func adjudicateColor(field string, cands []Scalar[ColorDesc]) (ColorDesc, *ConflictRecord) {
	sorted := sortScalars(cands)
	winner := sorted[0]
	distinct := map[ColorDesc]bool{}
	for _, c := range sorted {
		distinct[c.Value] = true
	}
	if len(distinct) > 1 {
		return winner.Value, makeRecord(field, sorted)
	}
	return winner.Value, nil
}

// sortScalars orders candidates by descending origin precedence; ties keep
// a stable order so adjudication is deterministic across runs.
func sortScalars[T comparable](cands []Scalar[T]) []Scalar[T] {
	out := append([]Scalar[T](nil), cands...)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Origin.Precedence() > out[j].Origin.Precedence()
	})
	return out
}

func makeRecord[T comparable](field string, sorted []Scalar[T]) *ConflictRecord {
	losers := ""
	for i := 1; i < len(sorted); i++ {
		if i > 1 {
			losers += ","
		}
		losers += string(sorted[i].Origin)
	}
	return &ConflictRecord{Field: field, Winner: string(sorted[0].Origin), Losers: losers}
}

// validateCrop rejects crops outside the coded frame or with non-positive
// dimensions, preserving the source track in the structured error.
func validateCrop(c Crop, codedW, codedH int, tm TrackMeta) error {
	if c.Width <= 0 || c.Height <= 0 {
		return NewError(StageNormalize, KindInvalidCrop,
			fmt.Sprintf("crop %s has non-positive dimensions", c)).withTrack(tm.Index)
	}
	if c.X < 0 || c.Y < 0 {
		return NewError(StageNormalize, KindInvalidCrop,
			fmt.Sprintf("crop %s has negative origin", c)).withTrack(tm.Index)
	}
	if c.X+c.Width > codedW || c.Y+c.Height > codedH {
		return NewError(StageNormalize, KindInvalidCrop,
			fmt.Sprintf("crop %s exceeds coded frame %dx%d", c, codedW, codedH)).withTrack(tm.Index)
	}
	return nil
}

func hasOrigin(cands []Scalar[int], o Origin) bool {
	for _, c := range cands {
		if c.Origin == o {
			return true
		}
	}
	return false
}

func hasOriginCrop(cands []Scalar[Crop], o Origin) bool {
	for _, c := range cands {
		if c.Origin == o {
			return true
		}
	}
	return false
}

// withTrack attaches the track index to a normalization error.
func (e *Error) withTrack(idx int) *Error {
	cp := *e
	cp.Track = idx
	return &cp
}
