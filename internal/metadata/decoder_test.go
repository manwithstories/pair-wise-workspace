package metadata

import (
	"os"
	"path/filepath"
	"testing"

	"metaaudit/internal/fault"
	"metaaudit/internal/segfile"
)

func writeSeg(t *testing.T, name string, frames []segfile.Frame) string {
	t.Helper()
	dir := t.TempDir()
	data, err := segfile.Encode(frames)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDecodeHappyPathPreservesOffsets(t *testing.T) {
	var fl fault.Log
	dec, err := NewDecoder(90000, &fl)
	if err != nil {
		t.Fatal(err)
	}
	payload := "00:00:01.000 --> 00:00:02.000\nhello cue"
	frames := []segfile.Frame{
		{Tag: segfile.TagVTT, PTS: 90000, Payload: []byte(payload)},
		{Tag: segfile.TagID3, PTS: 180000, Payload: []byte("TIT2=news")},
		{Tag: segfile.TagEMSG, PTS: 270000, Payload: []byte("scheme=urn:scte")},
	}
	path := writeSeg(t, "s0.seg", frames)
	res := dec.DecodeSegment("v0", 0, path, false)
	if res.Status != "ok" {
		t.Fatalf("status = %s (%s)", res.Status, res.Reason)
	}
	if len(res.Events) != 3 || res.Events[0].Kind != KindVTT ||
		res.Events[1].Kind != KindID3 || res.Events[2].Kind != KindEMSG {
		t.Fatalf("events wrong: %+v", res.Events)
	}
	if res.Events[0].ByteOffset != int64(len(segfile.Magic)) {
		t.Fatalf("original offset not preserved: %d", res.Events[0].ByteOffset)
	}
	if res.FirstPTS != 90000 || res.LastPTS != 270000 {
		t.Fatalf("brackets wrong: %d..%d", res.FirstPTS, res.LastPTS)
	}
}

func TestTruncationAndCRCRecordExactOffsets(t *testing.T) {
	var fl fault.Log
	dec, _ := NewDecoder(90000, &fl)
	frames := []segfile.Frame{
		{Tag: segfile.TagVTT, PTS: 90000, Payload: []byte("00:00:01.000 --> 00:00:02.000\nx")},
		{Tag: segfile.TagFILL, PTS: 180000, Payload: segfile.MakeFiller(9, 80)},
	}
	good, _ := segfile.Encode(frames)

	// Truncated: cut inside the second frame.
	truncPath := filepath.Join(t.TempDir(), "trunc.seg")
	cut := len(segfile.Magic) + segfile.FrameHeaderLen + len(frames[0].Payload) + 12
	if err := os.WriteFile(truncPath, good[:cut], 0o644); err != nil {
		t.Fatal(err)
	}
	res := dec.DecodeSegment("v0", 1, truncPath, false)
	if res.Status != "quarantined" || !fl.HasCode(fault.CodeTruncated) {
		t.Fatalf("truncation not quarantined: %+v", res)
	}
	r := fl.Snapshot()[0]
	if r.ByteOffset != int64(len(segfile.Magic)+segfile.FrameHeaderLen+len(frames[0].Payload)) {
		t.Fatalf("truncation offset = %d", r.ByteOffset)
	}

	// CRC: flip one known filler byte.
	bad := append([]byte(nil), good...)
	fillPayload := len(segfile.Magic) + segfile.FrameHeaderLen + len(frames[0].Payload) + segfile.FrameHeaderLen
	bad[fillPayload+25] ^= 0x0F
	crcPath := filepath.Join(t.TempDir(), "crc.seg")
	if err := os.WriteFile(crcPath, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	res = dec.DecodeSegment("v0", 2, crcPath, false)
	if res.Status != "quarantined" {
		t.Fatalf("crc not quarantined: %+v", res)
	}
	var crcRec fault.Record
	for _, rec := range fl.Snapshot() {
		if rec.Code == fault.CodeCRC {
			crcRec = rec
		}
	}
	if crcRec.ByteOffset != int64(fillPayload+25) {
		t.Fatalf("crc offset = %d, want %d", crcRec.ByteOffset, fillPayload+25)
	}
}

func TestMissingSegmentIsSkippedNotFilled(t *testing.T) {
	var fl fault.Log
	dec, _ := NewDecoder(90000, &fl)
	res := dec.DecodeSegment("v1", 7, filepath.Join(t.TempDir(), "ghost.seg"), true)
	if res.Status != "skipped" || len(res.Events) != 0 {
		t.Fatalf("missing segment mishandled: %+v", res)
	}
}

func TestPTSWrapResetAndDuplicate(t *testing.T) {
	var fl fault.Log
	dec, _ := NewDecoder(90000, &fl)
	const mod = int64(1) << 33
	nearTop := mod - 45000 // one half-second before the 33-bit edge
	cases := []struct {
		name   string
		frames []segfile.Frame
		want   fault.Code
	}{
		{"wrap", []segfile.Frame{
			{Tag: segfile.TagSEI, PTS: nearTop, Payload: []byte("a")},
			{Tag: segfile.TagSEI, PTS: 45000, Payload: []byte("b")},
		}, fault.CodePTSWrap},
		{"reset", []segfile.Frame{
			{Tag: segfile.TagSEI, PTS: 900000, Payload: []byte("c")},
			{Tag: segfile.TagSEI, PTS: 100000, Payload: []byte("d")},
		}, fault.CodePTSReset},
		{"duplicate", []segfile.Frame{
			{Tag: segfile.TagSEI, PTS: 50000, Payload: []byte("e")},
			{Tag: segfile.TagSEI, PTS: 50000, Payload: []byte("f")},
		}, fault.CodeDuplicatePTS},
	}
	for _, tc := range cases {
		fl = fault.Log{}
		dec, _ = NewDecoder(90000, &fl)
		path := writeSeg(t, tc.name+".seg", tc.frames)
		dec.DecodeSegment("v0", 0, path, false)
		if !fl.HasCode(tc.want) {
			t.Fatalf("%s: expected %s, got %+v", tc.name, tc.want, fl.Snapshot())
		}
	}
	// Unwrapped timeline stays monotonic across the rollover.
	fl = fault.Log{}
	dec, _ = NewDecoder(90000, &fl)
	path := writeSeg(t, "wrap.seg", cases[0].frames)
	res := dec.DecodeSegment("v0", 0, path, false)
	if res.Events[1].PTS <= res.Events[0].PTS {
		t.Fatalf("unwrap not monotonic: %d -> %d", res.Events[0].PTS, res.Events[1].PTS)
	}
	if res.Events[1].RawPTS != 45000 {
		t.Fatalf("raw PTS not preserved: %d", res.Events[1].RawPTS)
	}
}

func TestUnwrapDirect(t *testing.T) {
	const mod = int64(1) << 33
	pts, wrapped := unwrap(45000, mod-45000, true)
	if !wrapped || pts != mod+45000 {
		t.Fatalf("unwrap = %d, wrapped=%v", pts, wrapped)
	}
	if pts, _ := unwrap(1000, 0, false); pts != 1000 {
		t.Fatalf("first sample unwrap wrong: %d", pts)
	}
	// Small backwards step is a reset, not a wrap.
	if _, wrapped := unwrap(100000, 100090, true); wrapped {
		t.Fatal("minor backwards step misread as wrap")
	}
}

func TestBadMagicIsSkipped(t *testing.T) {
	var fl fault.Log
	dec, _ := NewDecoder(90000, &fl)
	p := filepath.Join(t.TempDir(), "bad.seg")
	if err := os.WriteFile(p, []byte("NOTMSEG!!padding1234"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := dec.DecodeSegment("v0", 0, p, false)
	if res.Status != "skipped" {
		t.Fatalf("bad magic should skip, got %s", res.Status)
	}
}
