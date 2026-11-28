package parse

import (
	"encoding/binary"
	"errors"
	"testing"

	"mediasync/internal/model"
	"mediasync/internal/timebase"
)

// seiRBSP builds the fixed SEI fields plus an arbitrary payload. Field
// values in tests avoid bare 0x03 bytes so the RBSP itself is legal.
func seiRBSP(payloadType byte, timescale, pts, duration uint32, payload []byte) []byte {
	rbsp := make([]byte, 0, seiFixedSize+len(payload))
	rbsp = append(rbsp, payloadType)
	var u4 [4]byte
	binary.BigEndian.PutUint32(u4[:], timescale)
	rbsp = append(rbsp, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], pts)
	rbsp = append(rbsp, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], duration)
	rbsp = append(rbsp, u4[:]...)
	return append(rbsp, payload...)
}

func seiNAL(payloadType byte, timescale, pts, duration uint32, payload []byte) []byte {
	rbsp := append([]byte{0x06}, seiRBSP(payloadType, timescale, pts, duration, payload)...)
	escaped := addEPB(rbsp)
	out := append([]byte{0, 0, 1}, 0, 0)
	binary.BigEndian.PutUint16(out[3:5], uint16(len(escaped)))
	return append(out, escaped...)
}

func TestParseSEIHappyPath(t *testing.T) {
	// timescale 48000 (0xBB80) contains no 0x03 byte, so the fixed fields
	// round-trip without any emulation prevention interaction.
	nal := seiNAL(0x05, 48000, 0, 192000, []byte("user-data"))
	events, err := ParseSEI("show/sei.bin", nal)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d", len(events))
	}
	ev := events[0]
	// 192000 samples at 48 kHz = 4 seconds on the 90 kHz grid.
	if ev.Kind != model.KindSEI || ev.Timescale != 48000 ||
		ev.StartTick != 0 || ev.EndTick != 4*timebase.TicksPerSecond {
		t.Fatalf("bad event %+v", ev)
	}
	if string(ev.Payload) != "user-data" {
		t.Fatalf("payload %q", ev.Payload)
	}
	if ev.Origin.Length != int64(len(nal)) {
		t.Fatalf("origin %+v", ev.Origin)
	}
}

func TestParseSEIEscapingRoundTrip(t *testing.T) {
	// Forbidden trigrams 00 00 {00,01,02} inside the payload must survive
	// EPB insertion and exact removal.
	payload := []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x02, 0xff}
	nal := seiNAL(0x04, 90000, 90000, 90000, payload)
	plainLen := nalHeaderSize + 1 + seiFixedSize + len(payload)
	if len(nal) == plainLen {
		t.Fatal("expected emulation prevention bytes in encoded NAL")
	}
	events, err := ParseSEI("f", nal)
	if err != nil {
		t.Fatal(err)
	}
	got := events[0].Payload
	if len(got) != len(payload) {
		t.Fatalf("payload length %d, want %d", len(got), len(payload))
	}
	for i := range payload {
		if got[i] != payload[i] {
			t.Fatalf("byte %d: %02x != %02x", i, got[i], payload[i])
		}
	}
	// Direct round trip on a crafted RBSP using only representable data
	// bytes (a 03 reached without 00 00 is an illegal escape by design).
	rbsp := []byte{0xab, 0x00, 0x00, 0x01, 0xcd, 0x00, 0x00, 0x00}
	back, err := removeEPB(addEPB(rbsp), "f", "sei", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != len(rbsp) {
		t.Fatalf("round trip length %d, want %d", len(back), len(rbsp))
	}
	for i := range rbsp {
		if back[i] != rbsp[i] {
			t.Fatalf("round trip byte %d: %02x != %02x", i, back[i], rbsp[i])
		}
	}
}

func TestParseSEIIllegalEscape(t *testing.T) {
	// Build a NAL then plant a bare 0x03 that is not preceded by 00 00.
	nal := seiNAL(0x04, 90000, 0, 1, []byte("abc"))
	body := nal[nalHeaderSize:]
	body[len(body)-1] = 0x03
	_, err := ParseSEI("show/sei.bin", nal)
	var me *model.Error
	if !errors.As(err, &me) || me.Code != model.ErrCodeInvalidSEI {
		t.Fatalf("got %v", err)
	}
	if me.BadByte < 0 || me.Track != "sei" {
		t.Fatalf("error missing position/track: %+v", me)
	}
	if me.ExitCode() != 3 {
		t.Fatalf("exit %d, want 3", me.ExitCode())
	}
	if nal[me.BadByte] != 0x03 {
		t.Fatalf("bad byte points at %02x, want 03", nal[me.BadByte])
	}
}

func TestParseSEITruncationAndZeroTimescale(t *testing.T) {
	nal := seiNAL(1, 48000, 0, 10, nil)
	if _, err := ParseSEI("f", nal[:nalHeaderSize+2]); err == nil {
		t.Fatal("truncated NAL must fail")
	} else {
		var me *model.Error
		if !errors.As(err, &me) || me.Code != model.ErrCodeTruncatedFrame {
			t.Fatalf("got %v", err)
		}
	}
	badStart := append([]byte{1, 2, 3}, nal[3:]...)
	if _, err := ParseSEI("f", badStart); err == nil {
		t.Fatal("bad start code must fail")
	}
	zero := seiNAL(1, 0, 0, 10, nil)
	_, err := ParseSEI("f", zero)
	var me *model.Error
	if !errors.As(err, &me) || me.Code != model.ErrCodeZeroTimescale {
		t.Fatalf("zero timescale: %v", err)
	}
}

func TestRemoveEPBDirect(t *testing.T) {
	// 00 00 03 01 -> 00 00 01 (prevention byte removed, zeroes kept).
	out, err := removeEPB([]byte{0, 0, 3, 1}, "f", "sei", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out[0] != 0 || out[1] != 0 || out[2] != 1 {
		t.Fatalf("got % x", out)
	}
	// A 0x03 not preceded by two zeroes is illegal, positioned absolutely.
	_, err = removeEPB([]byte{1, 3}, "f", "sei", 10)
	var me *model.Error
	if !errors.As(err, &me) || me.Code != model.ErrCodeInvalidSEI || me.BadByte != 11 {
		t.Fatalf("got %v", err)
	}
}
