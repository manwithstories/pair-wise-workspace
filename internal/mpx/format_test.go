package mpx

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func writeSample(t *testing.T, path string, packets int) {
	t.Helper()
	streams := []StreamDesc{{
		Type: StreamAudio, Channels: 2, SampleRate: 48000,
		TimebaseNum: 1, TimebaseDen: 48000, StartPts: 1000,
		SampleCount: uint32(packets * 4), FrameLen: 4,
	}}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := NewWriter(f, streams)
	for i := 0; i < packets; i++ {
		w.AddPacket(RawPacket{
			Stream: 0, Pts: uint64(1000 + i*4),
			Payload: []byte{1, 2, 3, 4, 5, 6, 7, 8},
		})
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
}

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.mpx")
	writeSample(t, path, 10)
	h, err := ReadHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Index) != 10 || h.PacketCount != 10 {
		t.Fatalf("index=%d count=%d", len(h.Index), h.PacketCount)
	}
	res, err := ScanFile(path, h)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Packets) != 10 {
		t.Fatalf("packets=%d", len(res.Packets))
	}
	if len(res.Faults) != 0 || res.Truncated {
		t.Fatalf("unexpected faults: %+v", res.Faults)
	}
	// Index offsets must point exactly at packet boundaries.
	for _, p := range res.Packets {
		if !p.IndexKnown {
			t.Fatalf("packet ord=%d not matched to index", p.Ordinal)
		}
	}
}

func TestTruncationDetected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.mpx")
	writeSample(t, path, 8)
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, b[:len(b)-12], 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := ReadHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ScanFile(path, h)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated {
		t.Fatal("expected truncation flag")
	}
	found := false
	for _, f := range res.Faults {
		if f.Kind == "truncated_packet" {
			found = true
		}
	}
	if !found {
		t.Fatal("truncated_packet fault not reported")
	}
}

func TestCorruptPayloadDetected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.mpx")
	writeSample(t, path, 6)
	h, _ := ReadHeader(path)
	// Flip payload bytes of the third packet using its index offset.
	target := int64(h.Index[2].Offset) + 20
	b, _ := os.ReadFile(path)
	b[target] ^= 0xFF
	os.WriteFile(path, b, 0o644)
	res, err := ScanFile(path, h)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, f := range res.Faults {
		kinds[f.Kind] = true
	}
	if !kinds["corrupt_packet"] {
		t.Fatalf("corrupt_packet not detected, got %v", kinds)
	}
}

func TestCRC32Stable(t *testing.T) {
	a := CRC32([]byte("deterministic"))
	b := CRC32([]byte("deterministic"))
	if a != b || a == 0 {
		t.Fatal("crc must be stable and non-zero")
	}
	if bytes.Equal([]byte("x"), []byte("y")) {
		t.Fatal("sanity")
	}
}
