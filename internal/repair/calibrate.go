// Package repair maps source clock readings onto the program timeline using
// strictly increasing anchors and segmented linear interpolation.
package repair

import (
	"fmt"
	"sort"

	"metaflow/internal/manifest"
	"metaflow/internal/model"
)

// MaxCorrection is the largest drift a track may exhibit before it is
// rejected. A larger correction means the anchor set cannot explain the
// stream, so the track must not be published.
const MaxCorrection int64 = 5 * model.NsPerSecond

// Segment is one anchor interval in nanoseconds.
type Segment struct {
	SourceNs  int64
	ProgramNs int64
}

// Calibrator holds a track's anchor segments. It is safe for concurrent use
// after construction.
type Calibrator struct {
	trackID int
	segs    []Segment
}

// New builds a calibrator from the manifest anchors. Anchor ticks are
// converted to nanoseconds with exact integer arithmetic, and the converted
// source and program series must both be strictly increasing.
func New(t manifest.Track, programTimescale uint32) (*Calibrator, error) {
	c := &Calibrator{trackID: t.TrackID, segs: make([]Segment, 0, len(t.Anchors))}
	for i, a := range t.Anchors {
		src, err := model.TicksToNs(a.SourceTick, t.Timescale)
		if err != nil {
			return nil, model.WrapError(t.TrackID, model.StageCalibrate, model.CodeNumericOverflow,
				fmt.Sprintf("anchor %d source tick", i), err)
		}
		prog, err := model.TicksToNs(a.ProgramTick, programTimescale)
		if err != nil {
			return nil, model.WrapError(t.TrackID, model.StageCalibrate, model.CodeNumericOverflow,
				fmt.Sprintf("anchor %d program tick", i), err)
		}
		if i > 0 {
			prev := c.segs[i-1]
			if src <= prev.SourceNs || prog <= prev.ProgramNs {
				return nil, model.NewError(t.TrackID, model.StageCalibrate, model.CodeAnchorOrder,
					fmt.Sprintf("anchor %d not strictly increasing in nanosecond base", i))
			}
		}
		c.segs = append(c.segs, Segment{SourceNs: src, ProgramNs: prog})
	}
	if len(c.segs) < 2 {
		return nil, model.NewError(t.TrackID, model.StageCalibrate, model.CodeAnchorOrder,
			"need at least two usable anchors")
	}
	return c, nil
}

// Segments returns a copy of the anchor segments.
func (c *Calibrator) Segments() []Segment {
	out := make([]Segment, len(c.segs))
	copy(out, c.segs)
	return out
}

// Calibrate maps one record onto the program timeline. Times outside the
// anchor coverage are rejected outright: the kernel never extrapolates.
func (c *Calibrator) Calibrate(rec model.Record) (model.Event, error) {
	x := rec.SourceNs
	first, last := c.segs[0], c.segs[len(c.segs)-1]
	if x < first.SourceNs || x > last.SourceNs {
		return model.Event{}, model.NewError(c.trackID, model.StageCalibrate, model.CodeAnchorRange,
			fmt.Sprintf("source time %dns outside anchor coverage [%d,%d]", x, first.SourceNs, last.SourceNs)).
			WithOffset(rec.SourceOffset).WithTime(model.MediaTime{Ns: x})
	}
	// The last segment owns its right endpoint.
	idx := sort.Search(len(c.segs)-1, func(i int) bool { return x <= c.segs[i+1].SourceNs })
	if idx < 0 {
		idx = 0
	}
	a, b := c.segs[idx], c.segs[idx+1]
	span := b.SourceNs - a.SourceNs
	delta := b.ProgramNs - a.ProgramNs
	adv, err := model.MulDiv(x-a.SourceNs, delta, span)
	if err != nil {
		return model.Event{}, model.WrapError(c.trackID, model.StageCalibrate, model.CodeNumericOverflow,
			"interpolation overflow", err).WithOffset(rec.SourceOffset).WithTime(model.MediaTime{Ns: x})
	}
	prog, err := model.CheckedAdd(a.ProgramNs, adv)
	if err != nil {
		return model.Event{}, model.WrapError(c.trackID, model.StageCalibrate, model.CodeNumericOverflow,
			"interpolated time overflow", err).WithOffset(rec.SourceOffset)
	}
	corr, err := model.CheckedSub(prog, x)
	if err != nil {
		return model.Event{}, model.WrapError(c.trackID, model.StageCalibrate, model.CodeCorrectionTooBig,
			"correction overflow", err).WithOffset(rec.SourceOffset).WithTime(model.MediaTime{Ns: x})
	}
	if corr > MaxCorrection || corr < -MaxCorrection {
		return model.Event{}, model.NewError(c.trackID, model.StageCalibrate, model.CodeCorrectionTooBig,
			fmt.Sprintf("correction %dns exceeds limit", corr)).
			WithOffset(rec.SourceOffset).WithTime(model.MediaTime{Ns: x})
	}
	return model.Event{
		Record:       rec,
		TimeNs:       prog,
		CorrectionNs: corr,
		AnchorSeg:    idx,
	}, nil
}
