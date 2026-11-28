package align

import (
	"errors"
	"strings"
	"testing"

	"relayforge/internal/manifest"
	"relayforge/internal/timebase"
)

const ms = timebase.Duration(timebase.NanosPerMilli)

func seg(n int64, startMs, durMs int64) manifest.Segment {
	return manifest.Segment{
		Number:   n,
		Start:    timebase.Instant(startMs * int64(ms)),
		Duration: timebase.Duration(durMs) * ms,
		URI:      "seg" + itoa(int(n)) + ".ts",
	}
}

func rendition(id, track string, bandwidth int64, segs ...manifest.Segment) manifest.Rendition {
	return manifest.Rendition{ID: id, Name: id, Track: track, Bandwidth: bandwidth, Segments: segs}
}

func threeSlots() []manifest.Segment {
	return []manifest.Segment{seg(0, 0, 2000), seg(1, 2000, 2000), seg(2, 4000, 2000)}
}

func TestMatchAlignsExactRenditions(t *testing.T) {
	rends := []manifest.Rendition{
		rendition("1080p", manifest.TrackVideo, 4_000_000, threeSlots()...),
		rendition("720p", manifest.TrackVideo, 2_000_000, threeSlots()...),
		rendition("audio", manifest.TrackAudio, 0, threeSlots()...),
	}
	res, err := Match(rends, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Anchor != "1080p" {
		t.Errorf("anchor = %q, want highest-bandwidth video 1080p", res.Anchor)
	}
	if len(res.Groups) != 3 {
		t.Fatalf("groups = %d, want 3", len(res.Groups))
	}
	if res.Aligned != 3 {
		t.Errorf("aligned = %d, want 3", res.Aligned)
	}
	for _, g := range res.Groups {
		if !g.Complete(res.Renditions) {
			t.Errorf("group %d incomplete: %+v", g.Index, g.Members)
		}
	}
	if len(res.Missing) != 0 || len(res.Faults) != 0 {
		t.Errorf("unexpected missing=%v faults=%v", res.Missing, res.Faults)
	}
}

func TestMatchToleranceBoundary(t *testing.T) {
	// 2 ms drift is exactly at the inclusive tolerance; 3 ms exceeds it.
	// Drift is expressed as a start shift with the end pinned, so the
	// rendition timeline itself stays ordered.
	atTol := threeSlots()
	atTol[1] = seg(1, 2002, 1998)
	overTol := threeSlots()
	overTol[1] = seg(1, 2003, 1997)

	base := rendition("1080p", manifest.TrackVideo, 4_000_000, threeSlots()...)
	res, err := Match([]manifest.Rendition{
		base,
		rendition("720p", manifest.TrackVideo, 2_000_000, atTol...),
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.MaxSkew != 2*ms {
		t.Errorf("MaxSkew = %d, want 2ms", res.MaxSkew)
	}
	// Slot 1 shrank to 2000ms and the next starts 2ms early, so the end
	// difference is at most 2ms and stays within tolerance.
	if len(res.Faults) != 0 {
		t.Errorf("2ms drift should be within tolerance: %v", res.Faults)
	}

	res, err = Match([]manifest.Rendition{
		base,
		rendition("720p", manifest.TrackVideo, 2_000_000, overTol...),
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Faults) == 0 {
		t.Fatal("2.001ms drift was silently accepted")
	}
	if !strings.Contains(res.Faults[0].Code, "align-") {
		t.Errorf("fault code = %q", res.Faults[0].Code)
	}
	m, ok := res.Groups[1].Member("720p")
	if !ok || !m.Misaligned {
		t.Errorf("member not marked misaligned: %+v ok=%v", m, ok)
	}
	if m.Segment.Start != overTol[1].Start {
		t.Error("alignment rewrote the segment start")
	}
}

func TestMatchStrictModeReportsAnyDrift(t *testing.T) {
	r := threeSlots()
	r[2].Start += 3 // 3 ns
	base := rendition("1080p", manifest.TrackVideo, 4_000_000, threeSlots()...)
	res, err := Match([]manifest.Rendition{
		base,
		rendition("720p", manifest.TrackVideo, 2_000_000, r...),
	}, Options{Tolerance: -1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Faults) == 0 {
		t.Fatal("strict mode missed a 3ns drift")
	}
	if !strings.Contains(res.Faults[0].Error(), "track=video") ||
		!strings.Contains(res.Faults[0].Error(), "rendition=720p") {
		t.Errorf("fault lacks track/rendition: %s", res.Faults[0])
	}
}

func TestMatchMissingSlotIsNotCompressed(t *testing.T) {
	base := rendition("1080p", manifest.TrackVideo, 4_000_000, threeSlots()...)
	// 720p lost its middle segment: slots after the hole must keep their
	// original start times rather than shifting left.
	short := []manifest.Segment{seg(0, 0, 2000), seg(2, 4000, 2000)}
	res, err := Match([]manifest.Rendition{
		base,
		rendition("720p", manifest.TrackVideo, 2_000_000, short...),
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Missing) != 1 {
		t.Fatalf("missing = %v, want one slot", res.Missing)
	}
	miss := res.Missing[0]
	if miss.Rendition != "720p" || miss.Slot != 1 {
		t.Errorf("missing record = %+v", miss)
	}
	if miss.Start != timebase.Instant(2000*int64(ms)) {
		t.Errorf("missing start moved to %d, want 2000ms", miss.Start)
	}
	if got := res.Groups[2].Start; got != timebase.Instant(4000*int64(ms)) {
		t.Errorf("slot 2 start = %d, want unchanged 4000ms", got)
	}
	if _, ok := res.Groups[2].Member("720p"); !ok {
		t.Error("segment after the hole was not placed in its original slot")
	}
	if res.Aligned != 2 {
		t.Errorf("aligned = %d, want 2 (slot 1 incomplete)", res.Aligned)
	}
}

func TestMatchRejectsOverlap(t *testing.T) {
	base := rendition("1080p", manifest.TrackVideo, 4_000_000, threeSlots()...)
	overlapping := []manifest.Segment{seg(0, 0, 2500), seg(1, 2000, 2000), seg(2, 4000, 2000)}
	_, err := Match([]manifest.Rendition{
		base,
		rendition("720p", manifest.TrackVideo, 2_000_000, overlapping...),
	}, Options{})
	if err == nil {
		t.Fatal("overlapping timeline accepted")
	}
	var f *timebase.Fault
	if !errors.As(err, &f) || f.Code != "segment-overlap" {
		t.Fatalf("error = %v, want segment-overlap", err)
	}
}

func TestMatchReportsExtraSegments(t *testing.T) {
	base := rendition("1080p", manifest.TrackVideo, 4_000_000, threeSlots()...)
	longer := append(threeSlots(), seg(3, 6000, 2000))
	res, err := Match([]manifest.Rendition{
		base,
		rendition("720p", manifest.TrackVideo, 2_000_000, longer...),
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range res.Faults {
		if f.Code == "align-extra" {
			found = true
		}
	}
	if !found {
		t.Errorf("extra segment outside the grid was not reported: %v", res.FaultSummary())
	}
}

func TestMatchAnchorOverride(t *testing.T) {
	rends := []manifest.Rendition{
		rendition("1080p", manifest.TrackVideo, 4_000_000, threeSlots()...),
		rendition("720p", manifest.TrackVideo, 2_000_000, threeSlots()...),
	}
	res, err := Match(rends, Options{AnchorID: "720p"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Anchor != "720p" {
		t.Errorf("anchor = %q, want 720p", res.Anchor)
	}
	if _, err := Match(rends, Options{AnchorID: "nope"}); err == nil {
		t.Error("missing explicit anchor accepted")
	}
}

func TestMatchRequiresVideoAnchor(t *testing.T) {
	_, err := Match([]manifest.Rendition{
		rendition("audio", manifest.TrackAudio, 0, threeSlots()...),
	}, Options{})
	if err == nil || !strings.Contains(err.Error(), "anchor-missing") {
		t.Fatalf("audio-only alignment error = %v", err)
	}
}

func TestMissingAnchorSegmentLeavesEmptySlot(t *testing.T) {
	base := threeSlots()
	base[1].Missing = true // quarantined by the parser (duplicate reference)
	res, err := Match([]manifest.Rendition{
		rendition("1080p", manifest.TrackVideo, 4_000_000, base...),
		rendition("720p", manifest.TrackVideo, 2_000_000, threeSlots()...),
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Groups[1].Member("1080p"); ok {
		t.Fatal("quarantined anchor segment was placed as a member")
	}
	if len(res.Missing) != 1 || res.Missing[0].Rendition != "1080p" || res.Missing[0].Slot != 1 {
		t.Fatalf("missing = %v, want 1080p slot 1", res.Missing)
	}
	// The slot grid itself is unchanged: slot 2 keeps its original start.
	if got := res.Groups[2].Start; got != timebase.Instant(4000*int64(ms)) {
		t.Errorf("slot 2 start = %d, want 4000ms", got)
	}
	if res.Aligned != 2 {
		t.Errorf("aligned = %d, want 2", res.Aligned)
	}
}
