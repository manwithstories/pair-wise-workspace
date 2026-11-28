package parse

import (
	"os"
	"path/filepath"
	"testing"

	"metaflow/internal/manifest"
	"metaflow/internal/model"
)

// collect parses a track file and returns all records, failing on error.
func collect(t *testing.T, typ manifest.InputType, ts uint32, name string, data []byte) []model.Record {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	var out []model.Record
	tr := manifest.Track{TrackID: 3, Type: typ, Timescale: ts, Path: name}
	if err := ParseTrack(tr, path, func(r model.Record) error {
		out = append(out, r)
		return nil
	}); err != nil {
		t.Fatalf("ParseTrack: %v", err)
	}
	return out
}

// parseErr parses expecting failure and returns the MediaError.
func parseErr(t *testing.T, typ manifest.InputType, ts uint32, name string, data []byte) *model.MediaError {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	tr := manifest.Track{TrackID: 3, Type: typ, Timescale: ts, Path: name}
	err := ParseTrack(tr, path, func(model.Record) error { return nil })
	if err == nil {
		t.Fatal("expected error")
	}
	me, ok := model.AsMediaError(err)
	if !ok {
		t.Fatalf("not a MediaError: %v", err)
	}
	return me
}

func TestWebVTTRecordOffsetsAndTimes(t *testing.T) {
	src := "WEBVTT\n\nintro\n00:00:01.500 --> 00:00:03.000\nhello\n\n" +
		"00:01.000 --> 00:01.250 align:start\nworld\n"
	recs := collect(t, manifest.TypeWebVTT, 1000, "a.vtt", []byte(src))
	if len(recs) != 2 {
		t.Fatalf("got %d records", len(recs))
	}
	if recs[0].SourceNs != 1_500_000_000 || recs[0].DurationNs != 1_500_000_000 {
		t.Fatalf("rec0 ns=%d dur=%d", recs[0].SourceNs, recs[0].DurationNs)
	}
	wantOff := int64(len("WEBVTT\n\nintro\n"))
	if recs[0].SourceOffset != wantOff {
		t.Fatalf("rec0 offset=%d want %d", recs[0].SourceOffset, wantOff)
	}
	if src[recs[0].SourceOffset:recs[0].SourceOffset+3] != "00:" {
		t.Fatalf("offset not on timing line")
	}
	if recs[1].SourceNs != 1_000_000_000 || recs[1].DurationNs != 250_000_000 {
		t.Fatalf("rec1 ns=%d dur=%d", recs[1].SourceNs, recs[1].DurationNs)
	}
	if recs[1].Seq != 2 {
		t.Fatalf("seq=%d", recs[1].Seq)
	}
}

func TestWebVTTRejectsMissingHeaderAndBadTiming(t *testing.T) {
	me := parseErr(t, manifest.TypeWebVTT, 1000, "a.vtt", []byte("00:00:01.000 --> 00:00:02.000\n"))
	if me.Code != model.CodeMalformedRecord || me.Offset != 0 {
		t.Fatalf("err=%v", me)
	}
	me = parseErr(t, manifest.TypeWebVTT, 1000, "a.vtt", []byte("WEBVTT\n\n00:00:01 --> 00:00:02.000\n"))
	if me.Code != model.CodeMalformedRecord || me.Offset != 8 {
		t.Fatalf("err=%v", me)
	}
	me = parseErr(t, manifest.TypeWebVTT, 1000, "a.vtt", []byte("WEBVTT\n\n00:00:02.000 --> 00:00:01.000\n"))
	if me.Code != model.CodeMalformedRecord {
		t.Fatalf("err=%v", me)
	}
}

func TestLineReaderRecordCeiling(t *testing.T) {
	big := make([]byte, MaxRecordBytes+10)
	for i := range big {
		big[i] = 'a'
	}
	src := append([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n"), big...)
	me := parseErr(t, manifest.TypeWebVTT, 1000, "a.vtt", src)
	if me.Code != model.CodeRecordTooLarge {
		t.Fatalf("err=%v", me)
	}
}

func TestChaptersParsesTicksAndOffsets(t *testing.T) {
	src := "{\"start_tick\":0,\"end_tick\":1000,\"title\":\"open\"}\n" +
		"\n" +
		"{\"start_tick\":2500,\"end_tick\":3000,\"title\":\"panel\"}\n"
	recs := collect(t, manifest.TypeChapters, 1000, "a.jsonl", []byte(src))
	if len(recs) != 2 {
		t.Fatalf("got %d", len(recs))
	}
	if recs[1].SourceNs != 2_500_000_000 || recs[1].DurationNs != 500_000_000 {
		t.Fatalf("rec1=%+v", recs[1])
	}
	if recs[1].SourceOffset != int64(len("{\"start_tick\":0,\"end_tick\":1000,\"title\":\"open\"}\n\n")) {
		t.Fatalf("offset=%d", recs[1].SourceOffset)
	}
}

func TestChaptersRejectsMalformedAndUnknownField(t *testing.T) {
	me := parseErr(t, manifest.TypeChapters, 1000, "a.jsonl", []byte("{\"start_tick\":5,\n"))
	if me.Code != model.CodeMalformedRecord {
		t.Fatalf("err=%v", me)
	}
	me = parseErr(t, manifest.TypeChapters, 1000, "a.jsonl",
		[]byte("{\"start_tick\":0,\"end_tick\":5,\"title\":\"x\",\"extra\":1}\n"))
	if me.Code != model.CodeMalformedRecord {
		t.Fatalf("err=%v", me)
	}
	me = parseErr(t, manifest.TypeChapters, 1000, "a.jsonl",
		[]byte("{\"start_tick\":50,\"end_tick\":5,\"title\":\"x\"}\n"))
	if me.Code != model.CodeMalformedRecord || me.Offset != 0 {
		t.Fatalf("err=%v", me)
	}
}

func TestChaptersTickOverflow(t *testing.T) {
	me := parseErr(t, manifest.TypeChapters, 1, "a.jsonl",
		[]byte("{\"start_tick\":9223372036854775807,\"end_tick\":9223372036854775807,\"title\":\"x\"}\n"))
	if me.Code != model.CodeNumericOverflow || me.Offset != 0 {
		t.Fatalf("err=%v", me)
	}
}
