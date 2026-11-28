// Package metadata normalises rotation, crop and colour fields that may
// arrive conflicting across container, track and codec levels. Raw
// observations are always preserved on the track record; canonical
// values follow fixed source precedence and every conflict is reported
// through the shared error model.
package metadata

import (
	"fmt"
	"strconv"
	"strings"

	"archive/internal/model"
)

// precedence lists, highest priority first.
var (
	rotationOrder = []string{model.SrcDisplayMatrix, model.SrcRotateTag}
	cropOrder     = []string{model.SrcClap, model.SrcCodedSize}
	colorOrder    = []string{model.SrcCodecColor, model.SrcColorTag}
)

// Canonicalize computes the canonical rotation, crop and colour values
// of tr from its raw observations and returns one recoverable error per
// detected conflict. Observations are left untouched on the record.
func Canonicalize(tr *model.TrackRecord) []model.ErrorRecord {
	var errs []model.ErrorRecord
	tr.CanonicalRotation, errs = pick(tr, "rotation", tr.RotationObs, rotationOrder, equalRotation, errs)
	tr.CanonicalCrop, errs = pick(tr, "crop", tr.CropObs, cropOrder, equalCrop, errs)
	tr.CanonicalColor, errs = pick(tr, "colour", tr.ColorObs, colorOrder, equalColor, errs)
	return errs
}

// pick selects the canonical value by source precedence. Values from
// different sources that disagree produce a conflict record; the
// higher-precedence source still wins.
func pick(tr *model.TrackRecord, field string, obs []model.Observation,
	order []string, equal func(a, b string) bool, errs []model.ErrorRecord,
) (string, []model.ErrorRecord) {
	if len(obs) == 0 {
		return "", errs
	}
	best := -1
	canonical := ""
	for i, src := range order {
		for _, o := range obs {
			if o.Source != src {
				continue
			}
			if best == -1 {
				best, canonical = i, o.Value
				continue
			}
			if !equal(canonical, o.Value) {
				errs = append(errs, conflict(tr, field, canonical, order[best], o))
			}
		}
	}
	return canonical, errs
}

func conflict(tr *model.TrackRecord, field, canonical, canonSrc string, o model.Observation) model.ErrorRecord {
	ev := model.NewError(model.ErrMetaConflict, tr.AssetID, true,
		fmt.Sprintf("%s: %s=%q conflicts with canonical %s=%q", field, o.Source, o.Value, canonSrc, canonical))
	ev.StreamIndex = tr.StreamIndex
	return ev
}

// equalRotation compares degree strings modulo 360.
func equalRotation(a, b string) bool {
	da, oka := parseDegrees(a)
	db, okb := parseDegrees(b)
	if !oka || !okb {
		return a == b
	}
	d := da - db
	d = d - 360*float64(int64(d/360+0.5)-bool2int(d < 0))
	return d > -0.5 && d < 0.5
}

func parseDegrees(s string) (float64, bool) {
	s = strings.TrimSuffix(strings.TrimSpace(s), "deg")
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v, err == nil
}

func bool2int(b bool) int {
	if b {
		return 1
	}
	return 0
}

// equalCrop compares "WxH" clean-aperture strings.
func equalCrop(a, b string) bool {
	return a == b
}

// equalColor compares "primaries/transfer/space" triples field-wise so
// that unspecified (-) components never conflict.
func equalColor(a, b string) bool {
	pa, pb := strings.Split(a, "/"), strings.Split(b, "/")
	if len(pa) != 3 || len(pb) != 3 {
		return a == b
	}
	for i := range pa {
		if pa[i] == "-" || pb[i] == "-" || pa[i] == pb[i] {
			continue
		}
		return false
	}
	return true
}
