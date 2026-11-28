package metadata

import (
	"strings"
	"testing"

	"github.com/clearliu/archivectl/internal/catalog"
	"github.com/clearliu/archivectl/internal/fault"
)

func quadManifest() *catalog.Manifest {
	return &catalog.Manifest{
		Version: 1,
		Project: "meta",
		Layout: catalog.LayoutClaim{Name: "quad", Channels: 4,
			Map: map[string]string{"0": "L", "1": "R", "2": "Ls", "3": "Rs"}},
		Target: catalog.Target{Name: "pcm48-24-4", SampleRate: 48000, BitDepth: 24, Channels: 4, Layout: "quad"},
		Copies: []catalog.Copy{
			{ID: "p", Path: "p.wav", Role: "primary", Range: catalog.FrameRange{Start: 0, End: 10}, ChunkSize: 10},
			{ID: "b", Path: "b.wav", Role: "backup", Range: catalog.FrameRange{Start: 0, End: 10}, ChunkSize: 10},
		},
	}
}

func observed4() map[string]Facts {
	return map[string]Facts{"p": {Channels: 4, SampleRate: 48000, Bits: 24}, "b": {Channels: 4, SampleRate: 48000, Bits: 24}}
}

func TestReconcileCleanQuad(t *testing.T) {
	res, err := Reconcile(Input{Manifest: quadManifest(), Observed: observed4()})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ChannelMap) != 4 || res.ChannelMap[0] != 0 || res.ChannelMap[2] != 2 || res.ChannelMap[3] != 3 {
		t.Fatalf("channel map=%v", res.ChannelMap)
	}
	if len(res.Conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %+v", res.Conflicts)
	}
}

func TestReconcileRemapsWhenLayoutOrderDiffers(t *testing.T) {
	m := quadManifest()
	// copy declares Ls/Rs before L/R
	m.Layout = catalog.LayoutClaim{Name: "quad_alt", Channels: 4,
		Map: map[string]string{"0": "Ls", "1": "Rs", "2": "L", "3": "R"}}
	res, err := Reconcile(Input{Manifest: m, Observed: observed4()})
	if err != nil {
		t.Fatal(err)
	}
	want := []int{2, 3, 0, 1}
	for i := range want {
		if res.ChannelMap[i] != want[i] {
			t.Fatalf("map=%v want %v", res.ChannelMap, want)
		}
	}
}

func TestReconcileRefusesIncompleteLayout(t *testing.T) {
	m := quadManifest()
	m.Layout.Map = map[string]string{"0": "L", "1": "R", "2": "Ls"} // missing channel 3
	_, err := Reconcile(Input{Manifest: m, Observed: observed4()})
	if err == nil || fault.KindOf(err) != fault.KindConflict {
		t.Fatalf("want conflict, got %v", err)
	}
}

func TestReconcileRefusesDuplicateRole(t *testing.T) {
	m := quadManifest()
	m.Layout.Map = map[string]string{"0": "L", "1": "R", "2": "Ls", "3": "Ls"}
	_, err := Reconcile(Input{Manifest: m, Observed: observed4()})
	if err == nil || fault.KindOf(err) != fault.KindConflict {
		t.Fatalf("want conflict, got %v", err)
	}
}

func TestReconcileRefusesChannelCountMismatch(t *testing.T) {
	m := quadManifest()
	m.Target.Channels = 2
	m.Target.Layout = "stereo"
	_, err := Reconcile(Input{Manifest: m, Observed: observed4()})
	if err == nil || fault.KindOf(err) != fault.KindConflict {
		t.Fatalf("want conflict, got %v", err)
	}
}

func TestReconcileRefusesObservedMismatch(t *testing.T) {
	m := quadManifest()
	obs := observed4()
	obs["p"] = Facts{Channels: 2, SampleRate: 48000, Bits: 24}
	_, err := Reconcile(Input{Manifest: m, Observed: obs})
	if err == nil || fault.KindOf(err) != fault.KindConflict {
		t.Fatalf("want conflict, got %v", err)
	}
}

func TestLayoutConflictResolvedByPolicy(t *testing.T) {
	m := quadManifest()
	alt := catalog.LayoutClaim{Name: "quad_alt", Channels: 4,
		Map: map[string]string{"0": "L", "1": "R", "2": "Rs", "3": "Ls"}}
	m.Copies[0].Layout = &alt
	res, err := Reconcile(Input{Manifest: m, Policy: PolicyManifest, Observed: observed4()})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) == 0 || res.Conflicts[0].Field != "layout" {
		t.Fatalf("expected layout conflict, got %+v", res.Conflicts)
	}
	if !strings.Contains(res.Conflicts[0].Originals[0].Value, "quad") {
		t.Fatalf("originals must preserve claims: %+v", res.Conflicts[0])
	}
	// policy=primary must select the primary's own layout instead.
	res2, err := Reconcile(Input{Manifest: m, Policy: PolicyPrimary, Observed: observed4()})
	if err != nil {
		t.Fatal(err)
	}
	if res2.ChannelMap[2] != 3 || res2.ChannelMap[3] != 2 {
		t.Fatalf("primary policy map=%v", res2.ChannelMap)
	}
}

func TestColourConflictNeverTouchesChannelMap(t *testing.T) {
	m := quadManifest()
	in := Input{
		Manifest: m,
		Observed: observed4(),
		IXML: map[string][]byte{
			"p": []byte(`<BWFXML><COLOR channel="0">red</COLOR></BWFXML>`),
			"b": []byte(`<BWFXML><COLOR channel="0">blue</COLOR></BWFXML>`),
		},
	}
	res, err := Reconcile(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Colours) != 1 || res.Colours[0].Label != "red" {
		t.Fatalf("colours=%+v", res.Colours)
	}
	if res.Colours[0].Label == "L" || res.Colours[0].Label == "R" {
		t.Fatal("a colour label must not become a channel role")
	}
	if res.ChannelMap[0] != 0 || res.ChannelMap[1] != 1 {
		t.Fatalf("colour must not influence channel map: %v", res.ChannelMap)
	}
	var found bool
	for _, c := range res.Conflicts {
		if c.Field == "color[0]" && len(c.Originals) == 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected color[0] conflict preserving both labels: %+v", res.Conflicts)
	}
}

func TestColourFromManifestAndIXMLAgree(t *testing.T) {
	m := quadManifest()
	m.ColorTags = []catalog.ColorTag{{Copy: "p", Channel: 1, Label: "amber"}}
	res, err := Reconcile(Input{Manifest: m, Observed: observed4(),
		IXML: map[string][]byte{"p": []byte(`<x><COLOR channel="1">amber</COLOR></x>`)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Colours) != 1 || res.Colours[0].Conflict {
		t.Fatalf("agreeing claims must not conflict: %+v", res.Colours)
	}
}

func TestMalformedIXMLIsFormatError(t *testing.T) {
	m := quadManifest()
	_, err := Reconcile(Input{Manifest: m, Observed: observed4(),
		IXML: map[string][]byte{"p": []byte(`<BWFXML><COLOR channel="0">red`)}})
	if err == nil || fault.KindOf(err) != fault.KindFormat {
		t.Fatalf("want format error, got %v", err)
	}
}

func TestIXMLColourRequiresChannel(t *testing.T) {
	_, err := parseIXMLColours([]byte(`<x><COLOR>red</COLOR></x>`))
	if err == nil || fault.KindOf(err) != fault.KindFormat {
		t.Fatalf("want format error, got %v", err)
	}
}

func TestUnknownTargetLayout(t *testing.T) {
	m := quadManifest()
	m.Target.Layout = "atmos"
	_, err := Reconcile(Input{Manifest: m, Observed: observed4()})
	if err == nil || fault.KindOf(err) != fault.KindFormat {
		t.Fatalf("want format error, got %v", err)
	}
}

func TestManifestColourOutranksCopyIXML(t *testing.T) {
	m := quadManifest()
	m.ColorTags = []catalog.ColorTag{{Copy: "b", Channel: 0, Label: "manifest-blue"}}
	res, err := Reconcile(Input{Manifest: m, Policy: PolicyManifest, Observed: observed4(),
		IXML: map[string][]byte{"p": []byte(`<x><COLOR channel="0">copy-red</COLOR></x>`)}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Colours[0].Label != "manifest-blue" || res.Colours[0].Copy != "b" {
		t.Fatalf("manifest colour claim must win under policy=manifest: %+v", res.Colours[0])
	}
	// Under policy=primary the primary's iXML claim wins instead.
	res2, err := Reconcile(Input{Manifest: m, Policy: PolicyPrimary, Observed: observed4(),
		IXML: map[string][]byte{"p": []byte(`<x><COLOR channel="0">copy-red</COLOR></x>`)}})
	if err != nil {
		t.Fatal(err)
	}
	if res2.Colours[0].Label != "copy-red" {
		t.Fatalf("primary colour claim must win under policy=primary: %+v", res2.Colours[0])
	}
}
