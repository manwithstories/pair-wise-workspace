package manifest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"archivectl/internal/clock"
	"archivectl/internal/fingerprint"
	"archivectl/internal/media"
	"archivectl/internal/model"
	"archivectl/internal/silence"
)

func sampleManifest() *Manifest {
	return &Manifest{
		Version:   Version,
		CreatedAt: "2024-01-01T00:00:00Z",
		Input:     InputInfo{Path: "in.rtpf", Size: 100, SHA256: "abc", Records: 3},
		Params:    fingerprint.Params{TargetBitrate: 1_200_000, AudioCodec: "opus", VideoCodec: "h264", SegmentMaxMS: 6000, ThresholdDBFS: -45},
		Streams:   []StreamInfo{{Kind: "video", SSRC: "00001111", Rate: 90000}},
		Segments: []SegmentProduct{{
			Index:        1,
			Name:         "seg-001.mkv",
			FromUS:       6_000_000,
			ToUS:         12_000_000,
			DurationMS:   6000,
			FirstRecvSeq: 100,
			LastRecvSeq:  200,
			RTPRanges:    []media.SeqRange{{First: 100, Last: 200}},
			Silence:      []silence.Silence{{FromUS: 7_000_000, ToUS: 8_000_000, DurationMS: 1000}},
		}},
		Silence:   []silence.Silence{{FromUS: 7_000_000, ToUS: 8_000_000, DurationMS: 1000}},
		Uncertain: []clock.Interval{},
		Faults:    FaultSummary{Counts: map[string]int{string(model.ClassDroppedPacket): 2}, Status: map[string]string{}},
		Counters:  Counters{Received: 10, Emitted: 8, Dropped: 2},
		Quality:   Quality{BitrateTarget: 1_200_000, BitrateActual: 1_150_000, BitrateDeviationPct: -4.17, Segments: 1, SilenceMS: 1000},
	}
}

func TestWriteAtomicAndStable(t *testing.T) {
	dir := t.TempDir()
	m := sampleManifest()
	p1, h1, err := WriteAtomically(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := os.ReadFile(p1)
	_, h2, err := WriteAtomically(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 {
		t.Fatalf("manifest hash drifted: %s != %s", h1, h2)
	}
	var decoded Manifest
	if err := json.Unmarshal(b1, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Version != Version || len(decoded.Segments) != 1 {
		t.Fatalf("round trip lost data: %+v", decoded)
	}
	// No temp files may remain.
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.Name() != FileName {
			t.Fatalf("stray file: %s", e.Name())
		}
	}
}

func TestHashFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.bin")
	os.WriteFile(p, []byte("hello"), 0o644)
	sum, n, err := HashFile(p)
	if err != nil || n != 5 {
		t.Fatalf("hash err=%v n=%d", err, n)
	}
	if sum != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Fatalf("sum = %s", sum)
	}
}

func TestQualitySummary(t *testing.T) {
	q := Quality{BitrateTarget: 1200000, BitrateActual: 1150000, BitrateDeviationPct: -4.17, Segments: 3, SilenceMS: 500, DuplicateCount: 1, AlignmentErrorMS: 0}
	s := q.Summary()
	for _, want := range []string{"bitrate_target=1200000", "segments=3", "manifest_alignment_error_ms=0"} {
		if !strings.Contains(s, want) {
			t.Fatalf("summary %q missing %q", s, want)
		}
	}
}
