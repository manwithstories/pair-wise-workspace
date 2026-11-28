// Package align matches normalized renditions onto a slot grid derived from
// the anchor video rendition. It never rewrites a segment's start: a boundary
// that is further than the tolerance is reported, not repaired.
package align

import (
	"sort"

	"relayforge/internal/manifest"
	"relayforge/internal/timebase"
)

// DefaultTolerance is the maximum permitted boundary difference (2 ms).
const DefaultTolerance = 2 * timebase.Duration(timebase.NanosPerMilli)

// Options tunes matching.
type Options struct {
	// Tolerance is the maximum allowed |segment.Start - slot.Start| and
	// |segment.End - slot.End|. Zero selects DefaultTolerance. A negative
	// value disables the tolerance check entirely, which is useful for
	// proving that an injected drift is reported rather than smoothed.
	Tolerance timebase.Duration
	// AnchorID forces a specific rendition to define the slot grid. Empty
	// selects the highest-bandwidth video rendition.
	AnchorID string
}

func (o Options) tolerance() timebase.Duration {
	if o.Tolerance == 0 {
		return DefaultTolerance
	}
	return o.Tolerance
}

// strict reports whether any non-zero drift, however small, is a misalignment.
func (o Options) strict() bool { return o.Tolerance < 0 }

// Member is one rendition's segment placed into a slot. Offset is the signed
// start difference; it is retained for reporting and never applied.
type Member struct {
	Rendition    string           `json:"rendition"`
	Track        string           `json:"track"`
	SegmentIndex int              `json:"segment_index"`
	Segment      manifest.Segment `json:"segment"`
	Offset       timebase.Instant `json:"offset_ns"`
	EndOffset    timebase.Instant `json:"end_offset_ns"`
	Misaligned   bool             `json:"misaligned"`
}

// Group is one playback slot and the segments occupying it.
type Group struct {
	Index   int              `json:"index"`
	Start   timebase.Instant `json:"start_ns"`
	End     timebase.Instant `json:"end_ns"`
	Members []Member         `json:"members"`
}

// Member returns the member for a rendition and whether it exists.
func (g Group) Member(rendition string) (Member, bool) {
	for _, m := range g.Members {
		if m.Rendition == rendition {
			return m, true
		}
	}
	return Member{}, false
}

// Complete reports whether every rendition has a member in this group.
func (g Group) Complete(renditions []string) bool {
	for _, id := range renditions {
		if _, ok := g.Member(id); !ok {
			return false
		}
	}
	return true
}

// Missing marks one expected rendition/segment slot that has no source.
type Missing struct {
	Rendition string            `json:"rendition"`
	Track     string            `json:"track"`
	Slot      int               `json:"slot"`
	Start     timebase.Instant  `json:"start_ns"`
	Duration  timebase.Duration `json:"duration_ns"`
}

// Result is the aligned presentation.
type Result struct {
	Anchor       string            `json:"anchor"`
	SlotDuration timebase.Duration `json:"slot_duration_ns"`
	Renditions   []string          `json:"renditions"`
	Tracks       map[string]string `json:"tracks"`
	// Rendition metadata is carried through so the catalog can rebuild a
	// faithful master playlist without re-parsing the source.
	Codecs      map[string]string `json:"codecs,omitempty"`
	Resolutions map[string]string `json:"resolutions,omitempty"`
	Bandwidths  map[string]int64  `json:"bandwidths,omitempty"`
	Languages   map[string]string `json:"languages,omitempty"`
	Groups      []Group           `json:"groups"`
	Missing     []Missing         `json:"missing"`
	Faults      []*timebase.Fault `json:"faults,omitempty"`
	MaxSkew     timebase.Duration `json:"max_skew_ns"`
	Aligned     int               `json:"aligned_groups"`
}

// Match builds the slot grid and places every rendition onto it.
func Match(rends []manifest.Rendition, opts Options) (*Result, error) {
	if len(rends) == 0 {
		return nil, timebase.New(timebase.StageAlign, "no-renditions", "nothing to align")
	}
	tol := opts.tolerance()
	strict := opts.strict()
	anchorIdx := -1
	if opts.AnchorID != "" {
		for i, r := range rends {
			if r.ID == opts.AnchorID {
				anchorIdx = i
				break
			}
		}
		if anchorIdx < 0 {
			return nil, timebase.New(timebase.StageAlign, "anchor-missing",
				"requested anchor %q not found", opts.AnchorID)
		}
	} else {
		anchorIdx = pickAnchor(rends)
		if anchorIdx < 0 {
			return nil, timebase.New(timebase.StageAlign, "anchor-missing",
				"no video rendition with segments to anchor the slot grid")
		}
	}
	anchor := rends[anchorIdx]
	if len(anchor.Segments) == 0 {
		return nil, timebase.New(timebase.StageAlign, "anchor-empty",
			"anchor rendition %q has no segments", anchor.ID)
	}
	if err := checkOrdered(anchor); err != nil {
		return nil, err
	}
	res := &Result{
		Anchor:       anchor.ID,
		Renditions:   make([]string, 0, len(rends)),
		Tracks:       make(map[string]string, len(rends)),
		Codecs:       make(map[string]string, len(rends)),
		Resolutions:  make(map[string]string, len(rends)),
		Bandwidths:   make(map[string]int64, len(rends)),
		Languages:    make(map[string]string, len(rends)),
		SlotDuration: anchor.Segments[0].Duration,
		Groups:       make([]Group, len(anchor.Segments)),
	}
	for _, r := range rends {
		res.Renditions = append(res.Renditions, r.ID)
		res.Tracks[r.ID] = r.Track
		res.Codecs[r.ID] = r.Codecs
		res.Resolutions[r.ID] = r.Resolution
		res.Bandwidths[r.ID] = r.Bandwidth
		res.Languages[r.ID] = r.Language
	}
	for i, seg := range anchor.Segments {
		res.Groups[i] = Group{Index: i, Start: seg.Start, End: seg.End()}
	}
	// Place the anchor itself; its offsets are exact by construction. A
	// quarantined anchor segment leaves its slot empty rather than being
	// counted as present, so the gap is visible and the duplicate is not
	// carried into the output playlist.
	for i, seg := range anchor.Segments {
		if seg.Missing {
			continue
		}
		res.Groups[i].Members = append(res.Groups[i].Members, Member{
			Rendition: anchor.ID, Track: anchor.Track,
			SegmentIndex: i, Segment: seg,
		})
	}
	for ri, rend := range rends {
		if ri == anchorIdx {
			continue
		}
		if err := checkOrdered(rend); err != nil {
			return nil, err
		}
		placeRendition(res, rend, tol, strict)
	}
	// Missing slots are derived after every rendition is placed.
	for _, rend := range rends {
		for gi, g := range res.Groups {
			if _, ok := g.Member(rend.ID); ok {
				continue
			}
			res.Missing = append(res.Missing, Missing{
				Rendition: rend.ID, Track: rend.Track, Slot: gi,
				Start: g.Start, Duration: timebase.Duration(g.End - g.Start),
			})
		}
	}
	for _, g := range res.Groups {
		ok := true
		for _, id := range res.Renditions {
			m, present := g.Member(id)
			if !present || m.Misaligned {
				ok = false
				break
			}
		}
		if ok {
			res.Aligned++
		}
	}
	return res, nil
}

func pickAnchor(rends []manifest.Rendition) int {
	best := -1
	var bestBW int64 = -1
	for i, r := range rends {
		if r.Track != manifest.TrackVideo || len(r.Segments) == 0 {
			continue
		}
		if r.Bandwidth > bestBW {
			best, bestBW = i, r.Bandwidth
		}
	}
	return best
}

// checkOrdered verifies a rendition timeline is strictly forward-moving.
// Ordering is a structural property of the file, so it is always exact; the
// alignment tolerance never excuses an overlap.
func checkOrdered(r manifest.Rendition) error {
	if len(r.Segments) == 0 {
		return timebase.New(timebase.StageAlign, "rendition-empty",
			"rendition %q has no segments", r.ID).WithLocation(r.Track, r.ID, 0)
	}
	var prevEnd timebase.Instant
	for i, seg := range r.Segments {
		if seg.Duration <= 0 {
			return timebase.New(timebase.StageAlign, "segment-duration",
				"rendition %q segment %d has non-positive duration", r.ID, seg.Number).
				WithLocation(r.Track, r.ID, seg.Number)
		}
		if i > 0 && seg.Start < prevEnd {
			return timebase.New(timebase.StageAlign, "segment-overlap",
				"rendition %q segment %d starts %d ns before the previous end",
				r.ID, seg.Number, int64(prevEnd-seg.Start)).
				WithLocation(r.Track, r.ID, seg.Number)
		}
		prevEnd = seg.End()
	}
	return nil
}

func placeRendition(res *Result, rend manifest.Rendition, tol timebase.Duration, strict bool) {
	slotStart := func(i int) timebase.Instant { return res.Groups[i].Start }
	assigned := make(map[int]bool, len(rend.Segments))
	for si, seg := range rend.Segments {
		if seg.Missing {
			// A quarantined slot is deliberately left empty; it must not be
			// reported as a grid fault on top of its parse warning.
			continue
		}
		// Nearest slot by start; groups are sorted, so a binary search is exact.
		pos := sort.Search(len(res.Groups), func(i int) bool { return slotStart(i) >= seg.Start })
		cand := pos
		if pos > 0 && (pos == len(res.Groups) ||
			seg.Start-slotStart(pos-1) <= slotStart(pos)-seg.Start) {
			cand = pos - 1
		}
		if cand >= len(res.Groups) {
			cand = len(res.Groups) - 1
		}
		if cand < 0 {
			addFault(res, timebase.New(timebase.StageAlign, "align-extra",
				"rendition %q segment %d starts before the first slot", rend.ID, seg.Number).
				WithLocation(rend.Track, rend.ID, seg.Number), 0)
			continue
		}
		g := &res.Groups[cand]
		startOff := seg.Start - g.Start
		endOff := seg.End() - g.End
		// A segment may only land in a slot it actually overlaps; otherwise
		// it is boundary drift outside the grid, not a misplaced member.
		if seg.End() <= g.Start || seg.Start >= g.End {
			addFault(res, timebase.New(timebase.StageAlign, "align-extra",
				"rendition %q segment %d [%d,%d) does not overlap slot %d [%d,%d)",
				rend.ID, seg.Number, int64(seg.Start), int64(seg.End()),
				cand, int64(g.Start), int64(g.End)).
				WithLocation(rend.Track, rend.ID, seg.Number), 0)
			continue
		}
		if assigned[cand] {
			// Overlap is adjudicated before collision so a same-slot duplicate
			// of one rendition is reported as a duplicate, not a grid fault.
			addFault(res, timebase.New(timebase.StageAlign, "align-collision",
				"rendition %q segment %d maps onto slot %d which is already occupied",
				rend.ID, seg.Number, cand).WithLocation(rend.Track, rend.ID, seg.Number), 0)
			continue
		}
		misaligned := exceeds(startOff, tol, strict) || exceeds(endOff, tol, strict)
		g.Members = append(g.Members, Member{
			Rendition: rend.ID, Track: rend.Track, SegmentIndex: si, Segment: seg,
			Offset: startOff, EndOffset: endOff, Misaligned: misaligned,
		})
		assigned[cand] = true
		if exceeds(startOff, tol, strict) {
			addFault(res, timebase.New(timebase.StageAlign, "align-skew",
				"rendition %q segment %d starts %s from slot %d (tolerance %s)",
				rend.ID, seg.Number, signedDuration(startOff), cand, tol).
				WithLocation(rend.Track, rend.ID, seg.Number), 0)
		}
		if exceeds(endOff, tol, strict) {
			addFault(res, timebase.New(timebase.StageAlign, "align-boundary",
				"rendition %q segment %d ends %s from slot %d (tolerance %s)",
				rend.ID, seg.Number, signedDuration(endOff), cand, tol).
				WithLocation(rend.Track, rend.ID, seg.Number), 0)
		}
		if a := timebase.Abs(startOff); a > res.MaxSkew {
			res.MaxSkew = a
		}
		if a := timebase.Abs(endOff); a > res.MaxSkew {
			res.MaxSkew = a
		}
	}
}

// exceeds reports whether offset is outside tolerance. strict mode treats any
// non-zero offset as outside; otherwise the tolerance is inclusive.
func exceeds(offset timebase.Instant, tol timebase.Duration, strict bool) bool {
	if strict {
		return offset != 0
	}
	return timebase.Abs(offset) > tol
}

func addFault(res *Result, f *timebase.Fault, _ int) { res.Faults = append(res.Faults, f) }

func signedDuration(i timebase.Instant) string {
	if i < 0 {
		return "-" + timebase.Duration(-i).String() + "s"
	}
	return timebase.Duration(i).String() + "s"
}
