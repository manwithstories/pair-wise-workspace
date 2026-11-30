package scan

import (
	"bytes"
	"testing"

	"mediascan/internal/fault"
	"mediascan/internal/fixture"
)

func videoTrack() fixture.TrackSpec {
	return fixture.TrackSpec{
		ID: 1, Handler: "vide", Timescale: 90000, SampleCount: 10, Delta: 3000, SyncEvery: 2,
		Payload: func(i int) []byte { return bytes.Repeat([]byte{byte(i)}, 120) },
	}
}

func scanBytes(t *testing.T, data []byte, maxBox uint64) *ScanResult {
	t.Helper()
	s := NewScanner()
	if maxBox != 0 {
		s.MaxBoxSize = maxBox
	}
	return s.Scan(bytes.NewReader(data), uint64(len(data)))
}

func TestScanFindsTopLevelBoxes(t *testing.T) {
	data, err := fixture.Generate(fixture.MP4Options{Tracks: []fixture.TrackSpec{videoTrack()}})
	if err != nil {
		t.Fatal(err)
	}
	res := scanBytes(t, data, 0)
	if len(res.TopLevels) < 3 {
		t.Fatalf("want ftyp/moov/mdat, got %d top levels", len(res.TopLevels))
	}
	types := []string{res.TopLevels[0].Type, res.TopLevels[1].Type, res.TopLevels[2].Type}
	want := []string{"ftyp", "moov", "mdat"}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("top levels = %v, want %v", types, want)
		}
	}
	if res.Truncated {
		t.Fatal("a complete file must not be truncated")
	}
	if res.Faults.Len() != 0 {
		t.Fatalf("unexpected faults: %v", res.Faults.Items())
	}
}

func TestScanDescendsSampleTables(t *testing.T) {
	data, err := fixture.Generate(fixture.MP4Options{Tracks: []fixture.TrackSpec{videoTrack()}})
	if err != nil {
		t.Fatal(err)
	}
	res := scanBytes(t, data, 0)
	seen := map[string]bool{}
	for _, b := range res.Boxes {
		seen[b.Type] = true
	}
	for _, want := range []string{"moov", "trak", "mdia", "minf", "stbl", "stts", "stss", "stco", "mdat"} {
		if !seen[want] {
			t.Fatalf("box %s not scanned; saw %v", want, seen)
		}
	}
	// mdat must not be descended into.
	for _, b := range res.Boxes {
		if b.Type == "mdat" && b.Container {
			t.Fatal("mdat treated as a container")
		}
	}
}

func TestScanTruncationReportsOffset(t *testing.T) {
	big := videoTrack()
	big.SampleCount = 60
	data, err := fixture.Generate(fixture.MP4Options{Tracks: []fixture.TrackSpec{big}, TruncateAt: 4096})
	if err != nil {
		t.Fatal(err)
	}
	res := scanBytes(t, data, 0)
	if !res.Truncated {
		t.Fatal("expected truncation")
	}
	if res.TruncateOffset != 4096 {
		t.Fatalf("truncation offset = %d, want 4096", res.TruncateOffset)
	}
	f, ok := res.Faults.First(fault.KindTruncated)
	if !ok {
		t.Fatal("expected a truncated fault")
	}
	if f.Severity != fault.SeverityError {
		t.Fatal("truncation should be error severity")
	}
	if f.Bytes.End != 4096 {
		t.Fatalf("truncation range end = %d, want 4096", f.Bytes.End)
	}
	// The cut is inside mdat, so mdat must be the last top-level box.
	last := res.TopLevels[len(res.TopLevels)-1]
	if last.Type != "mdat" {
		t.Fatalf("last top-level box = %s, want mdat", last.Type)
	}
}

func TestScanOversizedBox(t *testing.T) {
	data := rawBox("ftyp", []byte("isom"))
	data = append(data, rawLargeBox("free", 1<<40, nil)...)
	res := scanBytes(t, data, 1024)
	f, ok := res.Faults.First(fault.KindStructure)
	if !ok {
		t.Fatalf("expected structure fault, got %v", res.Faults.Items())
	}
	if f.Bytes.Start == 0 {
		t.Fatalf("fault should locate the oversized box: %+v", f)
	}
}

func TestScanBoxSmallerThanHeader(t *testing.T) {
	// A 32-bit size of 4 cannot even hold its own header.
	data := []byte{0, 0, 0, 4, 'f', 'r', 'e', 'e'}
	res := scanBytes(t, data, 0)
	f, ok := res.Faults.First(fault.KindStructure)
	if !ok {
		t.Fatalf("expected structure fault, got %v", res.Faults.Items())
	}
	if f.Bytes != (fault.ByteRange{Start: 0, End: 8}) {
		t.Fatalf("fault range = %v", f.Bytes)
	}
}

// rawBox and rawLargeBox build deliberately invalid boxes with raw headers,
// independent of the fixture package helpers.
func rawBox(typ string, payload []byte) []byte {
	size := uint32(8 + len(payload))
	out := []byte{byte(size >> 24), byte(size >> 16), byte(size >> 8), byte(size)}
	out = append(out, typ...)
	return append(out, payload...)
}

func rawLargeBox(typ string, declared uint64, payload []byte) []byte {
	out := []byte{0, 0, 0, 1}
	out = append(out, typ...)
	for i := 7; i >= 0; i-- {
		out = append(out, byte(declared>>(8*i)))
	}
	return append(out, payload...)
}
