package segfile

import (
	"errors"
	"testing"
)

func sampleFrames() []Frame {
	return []Frame{
		{Tag: TagVTT, PTS: 90000, Payload: []byte("00:00:01.000 --> 00:00:02.000\nhello")},
		{Tag: TagFILL, PTS: 90000, Payload: MakeFiller(42, 64)},
		{Tag: TagEMSG, PTS: 180000, Payload: []byte("scheme=urn:test;id=e1")},
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	data, err := Encode(sampleFrames())
	if err != nil {
		t.Fatal(err)
	}
	frames, err := Decode(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(frames) != 3 || frames[0].Tag != TagVTT || frames[2].PTS != 180000 {
		t.Fatalf("round trip mismatch: %+v", frames)
	}
}

func TestEncodeRejectsBadTag(t *testing.T) {
	if _, err := Encode([]Frame{{Tag: "BAD", Payload: []byte("x")}}); err == nil {
		t.Fatal("expected tag validation error")
	}
}

func TestTruncationReportsFrameOffset(t *testing.T) {
	data, _ := Encode(sampleFrames())
	// Cut through the second frame's payload region.
	cut := len(Magic) + FrameHeaderLen + len(sampleFrames()[0].Payload) + 10
	_, err := Decode(data[:cut])
	var trunc *TruncationError
	if !errors.As(err, &trunc) {
		t.Fatalf("want *TruncationError, got %T %v", err, err)
	}
	if trunc.Offset != int64(len(Magic)+FrameHeaderLen+len(sampleFrames()[0].Payload)) {
		t.Fatalf("truncation offset = %d", trunc.Offset)
	}
}

func TestTruncationBelowMinimum(t *testing.T) {
	if _, err := Decode([]byte("MSEG1\n")); !errors.Is(err, ErrTruncated) {
		t.Fatalf("want ErrTruncated, got %v", err)
	}
	if _, err := Decode([]byte("XXXXXXX")); err == nil {
		t.Fatal("expected bad magic error")
	}
}

func TestCRCMismatchExactByteOffset(t *testing.T) {
	frames := sampleFrames()
	data, _ := Encode(frames)
	// Corrupt byte 30 inside the FILL payload (frame 1 payload starts at
	// magic + header + first frame region).
	fillStart := len(Magic) + FrameHeaderLen + len(frames[0].Payload) + FrameHeaderLen
	bad := append([]byte(nil), data...)
	bad[fillStart+30] ^= 0x5A
	got, err := Decode(bad)
	if err == nil {
		t.Fatal("expected CRC error")
	}
	var crcErr *CRCError
	if !errors.As(err, &crcErr) {
		t.Fatalf("want *CRCError, got %T %v", err, err)
	}
	if crcErr.Offset != int64(fillStart+30) {
		t.Fatalf("offset = %d, want %d", crcErr.Offset, fillStart+30)
	}
	if len(got) != 3 {
		t.Fatalf("frames should still be readable, got %d", len(got))
	}
}

func TestFillerIsDeterministic(t *testing.T) {
	a := MakeFiller(7, 128)
	b := RegenFiller(a)
	if string(a) != string(b) {
		t.Fatal("filler regeneration differs")
	}
	if len(a) != 136 {
		t.Fatalf("filler length = %d", len(a))
	}
}
