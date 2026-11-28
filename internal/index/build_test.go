package index

import (
	"path/filepath"
	"testing"

	"mediarc/internal/media"
)

func sampleTimeline() *media.Timeline {
	fl := media.NewFaultList()
	fl.Add(media.FaultMdatTailTruncated, 1, 7, 5000, 900, "tail lost")
	fl.SetState(0, media.GapUnresolved)
	mk := func(id string, kind media.EventKind, tick media.Ticks) media.Event {
		return media.Event{
			ID: id, Kind: kind, TrackID: 1, Tick: tick, Duration: 10,
			Located: true, Label: id,
			Sample: media.SampleRef{TrackID: 1, Fragment: 0, Index: 1, Offset: 100, Size: 20},
		}
	}
	return &media.Timeline{
		Faults: fl,
		Events: []media.Event{
			mk("E000002", media.EventSEI, 200),
			mk("E000001", media.EventSubtitle, 100),
			mk("E000003", media.EventEmsg, 300),
			{ID: "E000004", Kind: media.EventEmsg, Located: false, Label: "ambiguous"},
		},
		Keyframes: []media.Keyframe{
			{Tick: 150, Sample: media.SampleRef{TrackID: 1, Offset: 50, Size: 10}},
			{Tick: 50, Sample: media.SampleRef{TrackID: 1, Offset: 10, Size: 10}},
			{Tick: 250, Sample: media.SampleRef{TrackID: 1, Offset: 90, Size: 10}},
		},
	}
}

func TestBuildSortsAndQueries(t *testing.T) {
	ix := Build(sampleTimeline(), [32]byte{1, 2, 3})
	if len(ix.Events) != 4 || len(ix.Keyframes) != 3 || len(ix.Gaps) != 1 {
		t.Fatalf("bad index contents: %+v", ix)
	}
	// Located events sorted by tick, unlocated last.
	if !ix.Events[0].Located || ix.Events[0].Tick != 100 ||
		ix.Events[1].Tick != 200 || ix.Events[2].Tick != 300 || ix.Events[3].Located {
		t.Fatalf("bad event order: %+v", ix.Events)
	}
	if ix.Keyframes[0].Tick != 50 || ix.Keyframes[2].Tick != 250 {
		t.Fatalf("bad keyframe order: %+v", ix.Keyframes)
	}
	kf, ok := ix.PrecedingKeyframe(220)
	if !ok || kf.Tick != 150 {
		t.Fatalf("bad preceding keyframe: %+v", kf)
	}
	if _, ok := ix.PrecedingKeyframe(49); ok {
		t.Fatal("no keyframe may precede the first one")
	}
	if kf, ok := ix.PrecedingKeyframe(250); !ok || kf.Tick != 250 {
		t.Fatalf("exact keyframe time must match: %+v", kf)
	}
	evs := ix.EventsInWindow(150, 300)
	if len(evs) != 2 || evs[0].Tick != 200 || evs[1].Tick != 300 {
		t.Fatalf("bad window: %+v", evs)
	}
	// Unresolved gaps are explicitly listed in the index.
	if ix.Gaps[0].State != media.GapUnresolved || ix.Gaps[0].ID != "G001" {
		t.Fatalf("gap not propagated: %+v", ix.Gaps[0])
	}
}

func TestDeterministicDigest(t *testing.T) {
	fp := [32]byte{9, 9, 9}
	d1 := Build(sampleTimeline(), fp).Digest()
	d2 := Build(sampleTimeline(), fp).Digest()
	if d1 != d2 {
		t.Fatal("identical inputs must produce identical digests")
	}
}

func TestMarshalRoundtrip(t *testing.T) {
	fp := [32]byte{7}
	ix := Build(sampleTimeline(), fp)
	data := ix.Marshal()
	back, err := Unmarshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if back.Digest() != ix.Digest() {
		t.Fatal("roundtrip changed the index")
	}
	if len(back.Events) != 4 || back.Events[0].ID != "E000001" ||
		back.Events[0].Sample.Offset != 100 || back.Gaps[0].Code != media.FaultMdatTailTruncated {
		t.Fatalf("roundtrip lost fields: %+v", back.Events[0])
	}
}

func TestVersionAndFingerprintChecks(t *testing.T) {
	fp := [32]byte{7}
	ix := Build(sampleTimeline(), fp)
	data := ix.Marshal()
	data[len("MRIDX001")+3] = 99 // bump version byte
	if _, err := Unmarshal(data); err == nil {
		t.Fatal("version mismatch must be rejected")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "index.mri")
	if err := ix.WriteFile(path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(path, fp); err != nil {
		t.Fatalf("matching fingerprint must load: %v", err)
	}
	if _, err := ReadFile(path, [32]byte{8}); err != ErrFingerprintMismatch {
		t.Fatalf("want fingerprint mismatch, got %v", err)
	}
}

func TestTruncatedIndexRejected(t *testing.T) {
	ix := Build(sampleTimeline(), [32]byte{1})
	data := ix.Marshal()
	for _, n := range []int{0, 5, len(data) / 2, len(data) - 1} {
		if _, err := Unmarshal(data[:n]); err == nil {
			t.Fatalf("truncated index (%d bytes) must be rejected", n)
		}
	}
}
