package parse

import (
	"encoding/binary"
	"errors"
	"testing"

	"mediasync/internal/model"
	"mediasync/internal/timebase"
)

func putUvar(dst []byte, v uint64) []byte {
	var buf [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(buf[:], v)
	return append(dst, buf[:n]...)
}

func textRecord(start, dur uint64, text string) []byte {
	b := putUvar(nil, start)
	b = putUvar(b, dur)
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(text)))
	b = append(b, l[:]...)
	return append(b, text...)
}

func chapterRecord(start uint64, title string) []byte {
	b := putUvar(nil, start)
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(title)))
	b = append(b, l[:]...)
	return append(b, title...)
}

func header(magic string, timescale uint32) []byte {
	b := []byte(magic)
	b = append(b, 1)
	var t [4]byte
	binary.BigEndian.PutUint32(t[:], timescale)
	return append(b, t[:]...)
}

func TestParseSubtitleHappyPath(t *testing.T) {
	data := header("MSUB", 1000)
	data = append(data, textRecord(0, 1000, "hello")...)   // 0..1s
	data = append(data, textRecord(2000, 500, "world")...) // 2s .. 2.5s
	events, err := ParseSubtitle("show/sub.bin", data)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events", len(events))
	}
	want := []struct{ s, e int64 }{
		{0, timebase.TicksPerSecond},
		{2 * timebase.TicksPerSecond, int64(2.5 * float64(timebase.TicksPerSecond))},
	}
	for i, ev := range events {
		if ev.StartTick != want[i].s || ev.EndTick != want[i].e {
			t.Errorf("event %d ticks [%d,%d], want [%d,%d]", i, ev.StartTick, ev.EndTick, want[i].s, want[i].e)
		}
		if ev.Origin.Offset < 0 || ev.Origin.Length <= 0 {
			t.Errorf("event %d missing origin range: %+v", i, ev.Origin)
		}
		if ev.Track != "subtitle" || ev.Source != "show/sub.bin" {
			t.Errorf("provenance fields wrong: %+v", ev)
		}
	}
	// The second record starts right after the first record's bytes.
	if events[1].Origin.Offset != int64(headerSize)+int64(len(textRecord(0, 1000, "hello"))) {
		t.Fatal("second origin offset must equal first record end")
	}
}

func TestParseSubtitleTruncation(t *testing.T) {
	good := append(header("MSUB", 1000), textRecord(0, 1000, "x")...)
	// Cut inside the text payload: declared length 1 but no payload byte.
	cut := append(header("MSUB", 1000))
	cut = putUvar(cut, 0)
	cut = putUvar(cut, 1000)
	cut = append(cut, 0, 0, 0, 1) // textlen=1, then EOF
	cases := []struct {
		name string
		data []byte
		code model.ErrorCode
	}{
		{"header", good[:4], model.ErrCodeTruncatedFrame},
		{"payload", cut, model.ErrCodeTruncatedFrame},
		{"magic", header("XXXX", 1000), model.ErrCodeBadMagic},
	}
	for _, c := range cases {
		_, err := ParseSubtitle("f", c.data)
		var me *model.Error
		if !errors.As(err, &me) || me.Code != c.code {
			t.Fatalf("%s: got %v, want code %s", c.name, err, c.code)
		}
		if me.BadByte < 0 {
			t.Fatalf("%s: error must carry bad byte", c.name)
		}
	}
	// Exact byte accounting for the payload cut.
	_, err := ParseSubtitle("f", cut)
	var me *model.Error
	errors.As(err, &me)
	if me.BadByte != int64(len(cut)) {
		t.Fatalf("bad byte %d, want %d", me.BadByte, len(cut))
	}
	if me.ExitCode() != 3 {
		t.Fatalf("exit code %d, want 3", me.ExitCode())
	}
}

func TestParseSubtitleZeroTimescaleAndDuration(t *testing.T) {
	if _, err := ParseSubtitle("f", header("MSUB", 0)); err == nil {
		t.Fatal("zero timescale must fail")
	} else {
		var me *model.Error
		if !errors.As(err, &me) || me.Code != model.ErrCodeZeroTimescale {
			t.Fatalf("got %v", err)
		}
	}
	bad := append(header("MSUB", 1000), textRecord(5, 0, "nope")...)
	_, err := ParseSubtitle("bad", bad)
	var me *model.Error
	if !errors.As(err, &me) || me.Code != model.ErrCodeZeroDuration {
		t.Fatalf("zero duration: got %v", err)
	}
	if me.BadByte != int64(headerSize) {
		t.Fatalf("bad byte %d, want %d", me.BadByte, headerSize)
	}
}

func TestParseChapter(t *testing.T) {
	data := header("MCHP", 48000)
	data = append(data, chapterRecord(48000, "Chapter A")...) // t = 1s
	events, err := ParseChapter("show/ch.bin", data)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != model.KindChapter {
		t.Fatalf("got %+v", events)
	}
	if events[0].StartTick != timebase.TicksPerSecond {
		t.Fatalf("tick %d, want %d", events[0].StartTick, timebase.TicksPerSecond)
	}
	if events[0].EndTick != events[0].StartTick {
		t.Fatal("chapter is a point event")
	}
	if _, err := ParseChapter("f", header("MCHP", 0)); err == nil {
		t.Fatal("chapter zero timescale must fail")
	}
}

func TestOversizeRecordRejectedBeforeRead(t *testing.T) {
	big := append(header("MSUB", 1000))
	big = putUvar(big, 0)
	big = putUvar(big, 1000)
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(model.MaxMetadataBytes+1))
	big = append(big, l[:]...)
	_, err := ParseSubtitle("f", big)
	var me *model.Error
	if !errors.As(err, &me) || me.Code != model.ErrCodeOversize {
		t.Fatalf("got %v", err)
	}
}
