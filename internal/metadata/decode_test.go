package metadata

import (
	"bytes"
	"testing"

	"mediascan/internal/fault"
	"mediascan/internal/fixture"
	"mediascan/internal/scan"
)

// buildFile assembles a file with a video track carrying SEI on its first
// sample, a text track, top-level emsg boxes and a chapter list.
func buildFile(t *testing.T) []byte {
	t.Helper()
	uuid := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	sei := fixture.SEIAVCC(fixture.UserDataUnregistered(uuid, "ad-break"))
	video := fixture.TrackSpec{
		ID: 1, Handler: "vide", Timescale: 90000, SampleCount: 6, Delta: 3000, SyncEvery: 1,
		Payload: func(i int) []byte {
			if i == 0 {
				return sei
			}
			return bytes.Repeat([]byte{0x42}, 64)
		},
	}
	text := fixture.TrackSpec{
		ID: 3, Handler: "text", Timescale: 1000, SampleCount: 2, Delta: 1000,
		Payload: func(i int) []byte {
			return []byte{0, 0, 0, 2, 'h', 'i', 0}
		},
	}
	chapters := fixture.ChapterList([]fixture.ChapterEntry{
		{Start100ns: 0, Title: "intro"},
		{Start100ns: 20_000_000, Title: "second"}, // 2.0 s
	})
	em := fixture.EmsgBox(fixture.EmsgOptions{
		Scheme: "urn:example:cue", Value: "1", Timescale: 90000,
		Presentation: 180_000, Duration: 9000, Data: []byte("cue-payload"),
	})
	return mustGenerate(t, fixture.MP4Options{
		MovieTimescale:  1000,
		Tracks:          []fixture.TrackSpec{video, text},
		ExtraTopLevel:   [][]byte{em},
		ExtraMovieLevel: [][]byte{chapters},
	})
}

func mustGenerate(t *testing.T, opts fixture.MP4Options) []byte {
	t.Helper()
	data, err := fixture.Generate(opts)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func scanFile(t *testing.T, data []byte) (*scan.ScanResult, []scan.Track) {
	t.Helper()
	res, err := scan.Build(bytes.NewReader(data), int64(len(data)), scan.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return res.Scan, res.Tracks
}

func TestDecodeEmsg(t *testing.T) {
	data := buildFile(t)
	sc, tracks := scanFile(t, data)
	res, err := Decode(bytes.NewReader(data), sc, tracks)
	if err != nil {
		t.Fatal(err)
	}
	var emsg *Event
	for i := range res.Events {
		if res.Events[i].Kind == KindEmsg {
			emsg = &res.Events[i]
		}
	}
	if emsg == nil {
		t.Fatalf("no emsg event; faults=%v", res.Faults.Items())
	}
	if emsg.Scheme != "urn:example:cue" || emsg.Value != "1" {
		t.Fatalf("emsg = %+v", emsg)
	}
	// 180000 ticks at 90000 Hz == 2.0 s.
	if emsg.Point.Micros != 2_000_000 {
		t.Fatalf("emsg micros = %d, want 2000000", emsg.Point.Micros)
	}
	if !emsg.Point.Exact {
		t.Fatal("2s at 90k should be exact in micros")
	}
	if string(emsg.Payload) != "cue-payload" {
		t.Fatalf("payload = %q", emsg.Payload)
	}
}

func TestDecodeSEI(t *testing.T) {
	data := buildFile(t)
	sc, tracks := scanFile(t, data)
	res, err := Decode(bytes.NewReader(data), sc, tracks)
	if err != nil {
		t.Fatal(err)
	}
	var sei *Event
	for i := range res.Events {
		if res.Events[i].Kind == KindSEI {
			sei = &res.Events[i]
		}
	}
	if sei == nil {
		t.Fatalf("no SEI event; faults=%v", res.Faults.Items())
	}
	if sei.TrackID != 1 {
		t.Fatalf("SEI track = %d", sei.TrackID)
	}
	if sei.Point.Micros != 0 {
		t.Fatalf("SEI micros = %d, want 0 (first sample DTS 0)", sei.Point.Micros)
	}
	if sei.Scheme != "uuid:01020304-0506-0708-090a-0b0c0d0e0f10" {
		t.Fatalf("SEI scheme = %s", sei.Scheme)
	}
}

func TestDecodeSubtitle(t *testing.T) {
	data := buildFile(t)
	sc, tracks := scanFile(t, data)
	res, err := Decode(bytes.NewReader(data), sc, tracks)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	for _, ev := range res.Events {
		if ev.Kind == KindSubtitle && ev.TrackID == 3 {
			n++
			if ev.Point.Micros != 0 && ev.Point.Micros != 1_000_000 {
				t.Fatalf("subtitle micros = %d", ev.Point.Micros)
			}
		}
	}
	if n != 2 {
		t.Fatalf("subtitle events = %d, want 2", n)
	}
}

func TestDecodeChapter(t *testing.T) {
	data := buildFile(t)
	sc, tracks := scanFile(t, data)
	res, err := Decode(bytes.NewReader(data), sc, tracks)
	if err != nil {
		t.Fatal(err)
	}
	var chapters []Event
	for _, ev := range res.Events {
		if ev.Kind == KindChapter {
			chapters = append(chapters, ev)
		}
	}
	if len(chapters) != 2 {
		t.Fatalf("chapters = %d, want 2; faults=%v", len(chapters), res.Faults.Items())
	}
	if chapters[1].Value != "second" || chapters[1].Point.Micros != 2_000_000 {
		t.Fatalf("second chapter = %+v", chapters[1])
	}
}

func TestDecodeDeterministicOrder(t *testing.T) {
	data := buildFile(t)
	sc, tracks := scanFile(t, data)
	a, _ := Decode(bytes.NewReader(data), sc, tracks)
	b, _ := Decode(bytes.NewReader(data), sc, tracks)
	if len(a.Events) != len(b.Events) {
		t.Fatal("event count differs between runs")
	}
	for i := range a.Events {
		if a.Events[i].Point.Micros > b.Events[i].Point.Micros {
			t.Fatalf("event %d out of order", i)
		}
		if a.Events[i].Kind != b.Events[i].Kind || a.Events[i].Point.Micros != b.Events[i].Point.Micros {
			t.Fatalf("event %d differs between runs", i)
		}
	}
}

func TestDecodeEmsgZeroTimescale(t *testing.T) {
	bad := fixture.EmsgBox(fixture.EmsgOptions{Scheme: "x", Timescale: 0})
	v := fixture.TrackSpec{
		ID: 1, Handler: "vide", Timescale: 90000, SampleCount: 1, Delta: 3000,
		Payload: func(int) []byte { return []byte{1, 2, 3, 4} },
	}
	data := mustGenerate(t, fixture.MP4Options{Tracks: []fixture.TrackSpec{v}, ExtraTopLevel: [][]byte{bad}})
	sc, tracks := scanFile(t, data)
	res, _ := Decode(bytes.NewReader(data), sc, tracks)
	if _, ok := res.Faults.First(fault.KindTimebase); !ok {
		t.Fatalf("want timebase fault, got %v", res.Faults.Items())
	}
}

func TestSplitAVCC(t *testing.T) {
	nals := splitAVCC([]byte{0, 0, 0, 3, 0x06, 1, 2, 0, 0, 0, 2, 9, 9})
	if len(nals) != 2 {
		t.Fatalf("nals = %d", len(nals))
	}
	if nals[0][0] != 0x06 || len(nals[0]) != 3 {
		t.Fatalf("nal0 = % x", nals[0])
	}
	// A truncated length is dropped, not fatal.
	if got := splitAVCC([]byte{0, 0, 1, 0, 1}); len(got) != 0 {
		t.Fatalf("truncated stream yielded %d nals", len(got))
	}
}

func TestSEIPayloads(t *testing.T) {
	raw := []byte{5, 4, 0xaa, 0xbb, 0xcc, 0xdd, 0x80}
	got := seiPayloads(raw)
	if len(got) != 1 {
		t.Fatalf("payloads = %d", len(got))
	}
	if got[0][0] != 5 {
		t.Fatalf("payload type = %d", got[0][0])
	}
	if !bytes.Equal(got[0][1:], []byte{0xaa, 0xbb, 0xcc, 0xdd}) {
		t.Fatalf("payload body = % x", got[0][1:])
	}
}

func TestStripEmulationPrevention(t *testing.T) {
	got := stripEmulationPrevention([]byte{0, 0, 3, 1, 0, 0, 3, 2})
	want := []byte{0, 0, 1, 0, 0, 2}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x want % x", got, want)
	}
}
