package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"bcastq/internal/media"
)

type nopCloser struct{ *bytes.Buffer }

func (nopCloser) Close() error { return nil }

func TestEmitValidJSONL(t *testing.T) {
	var buf bytes.Buffer
	j := NewJournalWriter(nopCloser{&buf})
	err := j.Emit(Line{
		Case: "clean", RepName: "720p", SourceHash: "abc",
		Keyframes: 2, GopMaxMS: 240, LineageMatch: true, Verdict: "ACCEPT",
		TargetBPS: 1_000_000, ActualBPS: 1_020_000, DeviationPct: 2.0,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = j.Emit(Line{Case: "truncated", FaultCode: media.FaultBoxTruncated,
		SampleOffset: 532, DamagedMS: 40, Verdict: "REJECT"})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 JSONL lines, got %d", len(lines))
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("line not valid JSON: %v", err)
	}
	if first["schema"] != "bcastq.lineage/v1" || first["tool_version"] != ToolVersion {
		t.Fatalf("metadata missing: %v", first)
	}
	if first["lineage_match"] != true || first["duplicate_outputs"] != float64(0) {
		t.Fatalf("default fields wrong: %v", first)
	}
	var second map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if second["fault_code"] != media.FaultBoxTruncated || second["sample_offset"] != float64(532) {
		t.Fatalf("fault fields wrong: %v", second)
	}
}

func TestFirstFault(t *testing.T) {
	fs := media.Faults{
		media.NewFault(media.FaultNALLengthInvalid, "x").WithOffset(77),
		media.NewFault(media.FaultIDRConflict, "y"),
	}
	code, off := FirstFault(fs)
	if code != media.FaultNALLengthInvalid || off != 77 {
		t.Fatalf("first fault wrong: %s %d", code, off)
	}
	if c, o := FirstFault(nil); c != "" || o != media.OffsetUnset {
		t.Fatalf("empty faults wrong: %s %d", c, o)
	}
}
