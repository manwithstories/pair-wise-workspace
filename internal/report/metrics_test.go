package report

import (
	"testing"

	"github.com/clearliu/archivectl/internal/analyze"
	"github.com/clearliu/archivectl/internal/metadata"
	"github.com/clearliu/archivectl/internal/normalize"
	"github.com/clearliu/archivectl/internal/recover"
)

func flatRender(frames, ch, bits int) *normalize.Result {
	r := &normalize.Result{Rate: 48000, Bits: bits, Channels: ch, SourceFrames: int64(frames)}
	for i := 0; i < frames; i++ {
		r.Frames = append(r.Frames, normalize.Frame{SourceIndex: int64(i), Samples: make([]int32, ch)})
	}
	return r
}

func TestComputeTargetMatchesProfile(t *testing.T) {
	norm := flatRender(1000, 4, 24)
	rec := &recover.Result{BackupFrames: 250}
	an := &analyze.Result{}
	m, err := Compute(norm, rec, an, 48000, 24, 4, int64(1000*4*3))
	if err != nil {
		t.Fatal(err)
	}
	if m.TargetBPS != 4608000 {
		t.Fatalf("target_bps=%d want 4608000", m.TargetBPS)
	}
	if m.ActualBPS != 4608000 {
		t.Fatalf("actual_bps=%d want 4608000", m.ActualBPS)
	}
	if m.BitrateDeltaPct != 0 {
		t.Fatalf("bitrate_delta_pct=%v want 0", m.BitrateDeltaPct)
	}
	if m.RecoveredFrames != 250 {
		t.Fatalf("recovered_frames=%d", m.RecoveredFrames)
	}
}

func TestManifestErrorZeroForExactMapping(t *testing.T) {
	norm := flatRender(48000, 4, 24)
	an := &analyze.Result{Segments: []analyze.Segment{
		{SourceStart: 100, SourceEnd: 5000, OutStart: 100, OutEnd: 5000},
		{SourceStart: 20000, SourceEnd: 21000, OutStart: 20000, OutEnd: 21000},
	}}
	m, err := Compute(norm, &recover.Result{}, an, 48000, 24, 4, 48000*12)
	if err != nil {
		t.Fatal(err)
	}
	if m.ManifestErrorUS != 0 {
		t.Fatalf("manifest_error_us=%d want 0", m.ManifestErrorUS)
	}
}

func TestComputeRejectsIncompleteProfile(t *testing.T) {
	if _, err := Compute(flatRender(10, 4, 24), &recover.Result{}, &analyze.Result{}, 0, 24, 4, 0); err == nil {
		t.Fatal("expected failure for zero rate")
	}
}

func TestBuildManifestStable(t *testing.T) {
	norm := flatRender(48000, 4, 24)
	rec := &recover.Result{Blocks: []recover.Block{
		{Index: 0, Start: 0, End: 24000, CopyID: "primary", Hash: "aa"},
		{Index: 1, Start: 24000, End: 48000, CopyID: "backup", Hash: "bb"},
	}}
	an := &analyze.Result{
		Segments:    []analyze.Segment{{Index: 0, SourceStart: 1000, SourceEnd: 2000, OutStart: 1000, OutEnd: 2000, Peak: 0.5, Fingerprint: "f"}},
		Silences:    []analyze.Silence{{SourceStart: 0, SourceEnd: 1000, Frames: 1000}},
		Fingerprint: analyze.Fingerprint{Algorithm: "sha256-frame-index-v1", Hash: "deadbeef"},
	}
	meta := &metadata.Resolution{
		LayoutName: "quad",
		Colours:    []metadata.ColourTag{{Channel: 0, Label: "red", Copy: "primary"}},
		Conflicts: []metadata.Conflict{{
			Field: "color[0]", Kept: metadata.Attributed{Copy: "primary", Value: "red"},
			Originals: []metadata.Attributed{{Copy: "primary", Value: "red"}, {Copy: "backup", Value: "blue"}},
			Policy:    metadata.PolicyManifest,
		}},
	}
	a, err := BuildManifest("pcm48-24-4", norm, rec, an, meta, "abc", 48000*12)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := BuildManifest("pcm48-24-4", norm, rec, an, meta, "abc", 48000*12)
	ea, _ := a.Encode()
	eb, _ := b.Encode()
	if string(ea) != string(eb) {
		t.Fatal("manifest encoding is not deterministic")
	}
	if a.MasterSHA256 != "abc" || len(a.Provenance) != 2 || len(a.Conflicts) != 1 {
		t.Fatalf("manifest incomplete: %+v", a)
	}
	if a.Segments[0].StartUS != 20833 {
		t.Fatalf("start_us=%d want 20833", a.Segments[0].StartUS)
	}
}
