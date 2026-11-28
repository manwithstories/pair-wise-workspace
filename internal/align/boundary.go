// Package align fans per-variant timelines back into one shared clock.
//
// Boundaries come from the authoritative index durations (EXTINF) converted
// to 90 kHz ticks, so an index gap or a quarantined segment still occupies
// its nominal slot and never shifts later boundaries. For every sequence
// number present on two or more variants, the end boundaries are compared:
// a difference greater than one tick is a blocking fault that stops
// publication. Index-gap and PTS-reset records raised during parsing are
// extended with an "align" trace point so the same root cause is visible
// across modules.
package align

import (
	"fmt"
	"sort"

	"metaaudit/internal/fanout"
	"metaaudit/internal/fault"
)

// MaxSkewTicks is the permitted shared-clock difference between
// corresponding boundaries of different variants.
const MaxSkewTicks int64 = 1

// Boundary is one variant's position at one sequence number.
type Boundary struct {
	Variant   string
	Seq       int64
	StartTick int64
	EndTick   int64
	// Present is false for index-gap placeholders (page missing).
	Present bool
	Status  string
	Reason  string
}

// Alignment is the fan-in result over all variants.
type Alignment struct {
	// Boundaries maps sequence number to one boundary per variant.
	Boundaries map[int64][]Boundary
	Seqs       []int64 // ascending
	// MaxSkew is the largest boundary difference observed.
	MaxSkew int64
	// Blocking means publication must stop.
	Blocking bool
}

// Align builds the shared timeline from variant runs and validates it.
func Align(runs []fanout.VariantRun, fl *fault.Log) *Alignment {
	a := &Alignment{Boundaries: map[int64][]Boundary{}}
	for _, run := range runs {
		var cursor int64
		for _, r := range run.Results {
			start := cursor
			end := start + r.DurationTicks
			present := r.Status != "skipped"
			a.Boundaries[r.Seq] = append(a.Boundaries[r.Seq], Boundary{
				Variant:   run.VariantID,
				Seq:       r.Seq,
				StartTick: start,
				EndTick:   end,
				Present:   present,
				Status:    r.Status,
				Reason:    r.Reason,
			})
			cursor = end
			a.Seqs = appendOnce(a.Seqs, r.Seq)
		}
	}
	sort.Slice(a.Seqs, func(i, j int) bool { return a.Seqs[i] < a.Seqs[j] })

	a.checkSkew(fl)
	a.traceRootCauses(fl)
	return a
}

// checkSkew compares end boundaries of each sequence across variants.
func (a *Alignment) checkSkew(fl *fault.Log) {
	for _, seq := range a.Seqs {
		bs := a.Boundaries[seq]
		if len(bs) < 2 {
			continue
		}
		min, max := bs[0].EndTick, bs[0].EndTick
		for _, b := range bs[1:] {
			if b.EndTick < min {
				min = b.EndTick
			}
			if b.EndTick > max {
				max = b.EndTick
			}
		}
		skew := max - min
		if skew > a.MaxSkew {
			a.MaxSkew = skew
		}
		if skew > MaxSkewTicks {
			a.Blocking = true
			fl.Add(fault.Record{
				Code: fault.CodeBoundarySkew, Severity: fault.SeverityBlocking,
				Seq: seq, ByteOffset: -1, Ticks: max, Stage: "align",
				Msg: fmt.Sprintf("boundary skew %d ticks exceeds %d-tick tolerance at seq %d",
					skew, MaxSkewTicks, seq),
			})
		}
	}
}

// traceRootCauses extends parsing-stage index-gap and PTS-reset records with
// an alignment-stage observation, enabling cross-module tracking.
func (a *Alignment) traceRootCauses(fl *fault.Log) {
	for _, r := range fl.Snapshot() {
		switch r.Code {
		case fault.CodeIndexGap:
			fl.Trace(r.ID, fault.TracePoint{
				Stage: "align",
				Msg:   "gap placeholder retained on shared timeline; later boundaries not shifted",
			})
		case fault.CodePTSReset:
			fl.Trace(r.ID, fault.TracePoint{
				Stage: "align",
				Msg:   "segment timeline kept on nominal EXTINF boundary pending reset review",
			})
		}
	}
}

// BoundaryAt returns the boundaries for one sequence number.
func (a *Alignment) BoundaryAt(seq int64) []Boundary { return a.Boundaries[seq] }

func appendOnce(seqs []int64, seq int64) []int64 {
	for _, s := range seqs {
		if s == seq {
			return seqs
		}
	}
	return append(seqs, seq)
}
