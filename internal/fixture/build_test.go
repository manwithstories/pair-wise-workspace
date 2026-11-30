package fixture

import (
	"bytes"
	"testing"

	"github.com/abema/go-mp4"
)

func videoTrack() TrackSpec {
	return TrackSpec{
		ID: 1, Handler: "vide", Timescale: 90000, SampleCount: 10, Delta: 3000, SyncEvery: 2,
		Payload: func(i int) []byte { return bytes.Repeat([]byte{byte(i)}, 120) },
	}
}

func audioTrack() TrackSpec {
	return TrackSpec{
		ID: 2, Handler: "soun", Timescale: 48000, SampleCount: 20, Delta: 1024,
		Payload: func(i int) []byte { return bytes.Repeat([]byte{byte(0x80 + i)}, 40) },
	}
}

func TestGenerateIsReadableByGoMP4(t *testing.T) {
	data, err := Generate(MP4Options{MovieTimescale: 1000, Tracks: []TrackSpec{videoTrack(), audioTrack()}})
	if err != nil {
		t.Fatal(err)
	}
	var boxes []string
	_, err = mp4.ReadBoxStructure(bytes.NewReader(data), func(h *mp4.ReadHandle) (interface{}, error) {
		boxes = append(boxes, h.BoxInfo.Type.String())
		if h.BoxInfo.Type == mp4.BoxTypeMoov() || h.BoxInfo.Type == mp4.BoxTypeTrak() ||
			h.BoxInfo.Type == mp4.BoxTypeMdia() || h.BoxInfo.Type == mp4.BoxTypeMinf() ||
			h.BoxInfo.Type == mp4.BoxTypeStbl() {
			return h.Expand()
		}
		return nil, nil
	})
	if err != nil {
		t.Fatalf("go-mp4 failed to parse generated file: %v", err)
	}
	for _, want := range []string{"ftyp", "moov", "trak", "mdia", "minf", "stbl", "stts", "stss", "stco", "mdat"} {
		if !hasBox(boxes, want) {
			t.Fatalf("generated file missing %s box; saw %v", want, boxes)
		}
	}
}

func hasBox(list []string, want string) bool {
	for _, b := range list {
		if b == want {
			return true
		}
	}
	return false
}

func TestGenerateDeterministic(t *testing.T) {
	a, err := Generate(MP4Options{Tracks: []TrackSpec{videoTrack(), audioTrack()}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate(MP4Options{Tracks: []TrackSpec{videoTrack(), audioTrack()}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("generation must be deterministic for identical inputs")
	}
}

func TestGenerateTruncates(t *testing.T) {
	big := videoTrack()
	big.SampleCount = 60
	data, err := Generate(MP4Options{Tracks: []TrackSpec{big}, TruncateAt: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 4096 {
		t.Fatalf("len = %d, want 4096", len(data))
	}
	if len(data) >= 8+8+8 {
		// The cut must land strictly inside the declared mdat, which is
		// verified in the scan tests; here we only prove a short file.
	}
}

func TestGenerateRejectsNoTracks(t *testing.T) {
	if _, err := Generate(MP4Options{}); err == nil {
		t.Fatal("expected error for zero tracks")
	}
}

func TestGenerateLargeBoxDeclaredSize(t *testing.T) {
	// A box that declares 64-bit size larger than the data present.
	payload := largeBox("free", 1<<40, nil)
	if len(payload) != 16 {
		t.Fatalf("large header len = %d", len(payload))
	}
	bi, err := mp4.ReadBoxInfo(bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if bi.Size != 1<<40 || bi.HeaderSize != 16 {
		t.Fatalf("parsed size=%d header=%d", bi.Size, bi.HeaderSize)
	}
}
