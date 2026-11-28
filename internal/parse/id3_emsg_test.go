package parse

import (
	"encoding/binary"
	"errors"
	"testing"

	"mediasync/internal/model"
	"mediasync/internal/timebase"
)

func id3Record(id string, pts uint64, payload []byte) []byte {
	b := []byte{byte(len(id))}
	b = append(b, id...)
	b = putUvar(b, pts)
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(payload)))
	b = append(b, l[:]...)
	return append(b, payload...)
}

func emsgBox(timescale, pts, duration, id uint32, payload []byte) []byte {
	const fixed = 28
	size := uint32(emsgHeaderSize + fixed + len(payload))
	b := make([]byte, 0, size)
	var u4 [4]byte
	binary.BigEndian.PutUint32(u4[:], size)
	b = append(b, u4[:]...)
	b = append(b, emsgType[:]...)
	b = append(b, emsgScheme[:]...)
	binary.BigEndian.PutUint32(u4[:], 1) // box version
	b = append(b, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], timescale)
	b = append(b, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], pts)
	b = append(b, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], duration)
	b = append(b, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], id)
	b = append(b, u4[:]...)
	binary.BigEndian.PutUint32(u4[:], uint32(len(payload)))
	b = append(b, u4[:]...)
	return append(b, payload...)
}

func TestParseID3HappyPath(t *testing.T) {
	data := header("MID3", 90000)
	data = append(data, id3Record("TXXX", 90000, []byte{0xde, 0xad})...)
	events, err := ParseID3("show/tags.bin", data)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d", len(events))
	}
	ev := events[0]
	if ev.Kind != model.KindID3 || ev.Text != "TXXX" || ev.StartTick != 90000 {
		t.Fatalf("bad event: %+v", ev)
	}
	if len(ev.Payload) != 2 || ev.Payload[0] != 0xde {
		t.Fatalf("payload lost: %x", ev.Payload)
	}
	if ev.Origin.Offset != int64(headerSize) {
		t.Fatalf("origin %+v", ev.Origin)
	}
}

func TestParseID3TruncationAndOversize(t *testing.T) {
	good := append(header("MID3", 90000), id3Record("T1", 1, []byte{1})...)
	if _, err := ParseID3("f", good[:6]); err == nil {
		t.Fatal("truncated file must fail")
	}
	// Declared payload larger than the file.
	bad := append(header("MID3", 90000))
	bad = append(bad, 2)
	bad = append(bad, 'T', '1')
	bad = putUvar(bad, 1)
	bad = append(bad, 0, 0, 0x10, 0) // 4096 payload bytes declared
	_, err := ParseID3("f", bad)
	var me *model.Error
	if !errors.As(err, &me) || me.Code != model.ErrCodeTruncatedFrame {
		t.Fatalf("got %v", err)
	}
	if me.BadByte != int64(len(bad)) {
		t.Fatalf("bad byte %d want %d", me.BadByte, len(bad))
	}
}

func TestParseEMSGHappyPath(t *testing.T) {
	box := emsgBox(1000, 0, 2000, 7, []byte("cue"))
	events, err := ParseEMSG("show/emsg.bin", box)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d", len(events))
	}
	ev := events[0]
	if ev.Kind != model.KindEMSG || ev.Timescale != 1000 {
		t.Fatalf("bad event %+v", ev)
	}
	if ev.StartTick != 0 || ev.EndTick != 2*timebase.TicksPerSecond {
		t.Fatalf("ticks [%d,%d]", ev.StartTick, ev.EndTick)
	}
	if ev.Origin.Length != int64(len(box)) || ev.Origin.Offset != 0 {
		t.Fatalf("origin %+v", ev.Origin)
	}
	// Two concatenated boxes parse independently.
	two := append(emsgBox(1000, 0, 10, 1, nil), emsgBox(1000, 20, 10, 2, nil)...)
	evs, err := ParseEMSG("f", two)
	if err != nil || len(evs) != 2 || evs[1].Origin.Offset != int64(len(box))-3 {
		t.Fatalf("two boxes: %v %+v", err, evs)
	}
}

func TestParseEMSGTruncatedAt73(t *testing.T) {
	box := emsgBox(1000, 0, 2000, 9, make([]byte, 64))
	if len(box) != 100 {
		t.Fatalf("test box length %d, want 100", len(box))
	}
	cut := box[:73]
	_, err := ParseEMSG("show/emsg.bin", cut)
	var me *model.Error
	if !errors.As(err, &me) {
		t.Fatalf("expected structured error, got %v", err)
	}
	if me.Code != model.ErrCodeTruncatedFrame {
		t.Fatalf("code %s, want TRUNCATED_FRAME", me.Code)
	}
	if me.BadByte != 73 || me.ExpectedByte != 100 {
		t.Fatalf("bad=%d expected=%d, want 73/100", me.BadByte, me.ExpectedByte)
	}
	if me.Track != "emsg" || me.Material != "show/emsg.bin" {
		t.Fatalf("provenance %+v", me)
	}
	if me.ExitCode() != 3 {
		t.Fatalf("exit %d", me.ExitCode())
	}
}

func TestParseEMSGZeroTimescaleAndBadBox(t *testing.T) {
	box := emsgBox(0, 0, 10, 1, nil)
	_, err := ParseEMSG("f", box)
	var me *model.Error
	if !errors.As(err, &me) || me.Code != model.ErrCodeZeroTimescale {
		t.Fatalf("zero timescale: %v", err)
	}
	wrong := emsgBox(1000, 0, 10, 1, nil)
	wrong[4] = 'X'
	if _, err := ParseEMSG("f", wrong); err == nil {
		t.Fatal("bad box type must fail")
	}
}
