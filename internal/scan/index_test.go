package scan

import (
	"bytes"
	"testing"

	"mediascan/internal/fault"
	"mediascan/internal/fixture"
)

func twoTrackFile(t *testing.T, videoSamples int) []byte {
	t.Helper()
	v := fixture.TrackSpec{
		ID: 1, Handler: "vide", Timescale: 90000, SampleCount: videoSamples, Delta: 3000, SyncEvery: 10,
		Payload: func(i int) []byte { return bytes.Repeat([]byte{byte(i)}, 100) },
	}
	a := fixture.TrackSpec{
		ID: 2, Handler: "soun", Timescale: 48000, SampleCount: videoSamples * 2, Delta: 1024,
		Payload: func(i int) []byte { return bytes.Repeat([]byte{byte(0x40 + i)}, 40) },
	}
	data, err := fixture.Generate(fixture.MP4Options{MovieTimescale: 1000, Tracks: []fixture.TrackSpec{v, a}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func parseFile(t *testing.T, data []byte) ([]Track, []fault.Fault) {
	t.Helper()
	res := scanBytes(t, data, 0)
	if res.Faults.HasErrors() {
		t.Fatalf("unexpected scan errors: %v", res.Faults.Items())
	}
	tracks, fs := parseTracks(bytes.NewReader(data), res.Boxes)
	return tracks, fs
}

func TestParseTracksHeaders(t *testing.T) {
	data := twoTrackFile(t, 20)
	tracks, faults := parseFile(t, data)
	if len(faults) != 0 {
		t.Fatalf("faults: %v", faults)
	}
	if len(tracks) != 2 {
		t.Fatalf("tracks = %d", len(tracks))
	}
	if tracks[0].ID != 1 || tracks[0].Handler != "vide" || tracks[0].Timescale != 90000 {
		t.Fatalf("video track = %+v", tracks[0])
	}
	if tracks[1].ID != 2 || tracks[1].Handler != "soun" || tracks[1].Timescale != 48000 {
		t.Fatalf("audio track = %+v", tracks[1])
	}
}

func TestParseTracksSamples(t *testing.T) {
	data := twoTrackFile(t, 20)
	tracks, _ := parseFile(t, data)
	v := tracks[0]
	if len(v.Samples) != 20 {
		t.Fatalf("video samples = %d", len(v.Samples))
	}
	// One chunk per track: samples must be contiguous and preserve sizes.
	prevEnd := uint64(0)
	for i, s := range v.Samples {
		if s.Number != i+1 {
			t.Fatalf("sample %d number = %d", i, s.Number)
		}
		if s.Size != 100 {
			t.Fatalf("sample %d size = %d", i, s.Size)
		}
		if i > 0 && s.Offset != prevEnd {
			t.Fatalf("sample %d offset %d not contiguous with %d", i, s.Offset, prevEnd)
		}
		prevEnd = s.End()
		if s.Duration != 3000 {
			t.Fatalf("sample %d duration = %d", i, s.Duration)
		}
		if s.DTS != uint64(i*3000) {
			t.Fatalf("sample %d dts = %d", i, s.DTS)
		}
	}
	if v.Samples[0].Offset < 8 {
		t.Fatalf("first sample offset %d should be inside mdat", v.Samples[0].Offset)
	}
}

func TestParseTracksSyncFlags(t *testing.T) {
	data := twoTrackFile(t, 20)
	tracks, _ := parseFile(t, data)
	v := tracks[0]
	if len(v.Sync) != 2 {
		t.Fatalf("sync count = %d, want 2 (samples 1 and 11)", len(v.Sync))
	}
	if !v.Samples[0].Sync || v.Samples[1].Sync {
		t.Fatal("sync flags misassigned: first sample must be sync, second not")
	}
	if !v.Samples[10].Sync || v.Samples[11].Sync {
		t.Fatal("sync flags misassigned around sample 11")
	}
	a := tracks[1]
	for _, s := range a.Samples {
		if !s.Sync {
			t.Fatal("track without stss must treat every sample as sync")
		}
	}
}

func TestParseTracksDuration(t *testing.T) {
	data := twoTrackFile(t, 20)
	tracks, _ := parseFile(t, data)
	if tracks[0].Duration != 20*3000 {
		t.Fatalf("video duration = %d", tracks[0].Duration)
	}
}

func TestBuildSamplesRejectsShortStts(t *testing.T) {
	tr := &Track{ID: 9, Handler: "vide", Timescale: 1000, Trak: Box{Offset: 0, Size: 10}}
	stsz := mp4Stsz(3, []uint32{10, 10, 10})
	stts := mp4Stts([]uint32{1}, []uint32{10}) // covers one sample only
	stsc := mp4Stsc(1, 3)
	samples, faults := buildSamples(tr, stsz, stts, stsc, []uint64{100}, map[uint32]bool{})
	if len(samples) != 1 {
		t.Fatalf("samples = %d, want 1", len(samples))
	}
	if len(faults) == 0 || faults[0].Kind != fault.KindStructure {
		t.Fatalf("want structure fault, got %v", faults)
	}
}

func TestBuildSamplesRejectsShortChunkCoverage(t *testing.T) {
	tr := &Track{ID: 9, Handler: "vide", Timescale: 1000, Trak: Box{Offset: 0, Size: 10}}
	stsz := mp4Stsz(4, []uint32{10, 10, 10, 10})
	stts := mp4Stts([]uint32{4}, []uint32{10})
	stsc := mp4Stsc(1, 2)
	samples, faults := buildSamples(tr, stsz, stts, stsc, []uint64{100}, map[uint32]bool{})
	if len(samples) != 2 {
		t.Fatalf("samples = %d, want 2", len(samples))
	}
	if len(faults) == 0 {
		t.Fatal("expected a coverage fault")
	}
}

func TestParseTracksTruncatedSampleTable(t *testing.T) {
	// Cut the file inside moov so the trak is present but the table is not.
	data := twoTrackFile(t, 20)
	res := scanBytes(t, data[:40], 0)
	if !res.Faults.HasErrors() {
		t.Fatal("synthetic short file should report errors")
	}
}
