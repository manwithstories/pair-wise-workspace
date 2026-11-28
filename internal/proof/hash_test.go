package proof

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"relay/internal/fanout"
	"relay/internal/fault"
)

func samplePackets() []fanout.Packet {
	return []fanout.Packet{
		{Seq: 0, Layer: fanout.KindHigh, BitDepth: 24, RelayStart: 0, Frames: 4800, Payload: []byte{1, 2, 3}},
		{Seq: 1, Layer: fanout.KindHigh, BitDepth: 24, RelayStart: 4800, Frames: 4800, Payload: []byte{4, 5, 6}},
		{Seq: 2, Layer: fanout.KindHigh, BitDepth: 24, Group: 0, IsParity: true, Payload: []byte{7, 8, 9}},
	}
}

func TestHashDependsOnPositionAndPayload(t *testing.T) {
	a := Hash64(fanout.KindHigh, 0, 24, []byte{1, 2, 3})
	b := Hash64(fanout.KindHigh, 0, 24, []byte{1, 2, 3})
	if a != b {
		t.Fatal("hash is not deterministic")
	}
	if Hash64(fanout.KindHigh, 0, 24, []byte{1, 2, 4}) == a {
		t.Fatal("payload change not reflected")
	}
	if Hash64(fanout.KindHigh, 4800, 24, []byte{1, 2, 3}) == a {
		t.Fatal("position change not reflected")
	}
	if Hash64(fanout.KindLow, 0, 24, []byte{1, 2, 3}) == a {
		t.Fatal("layer change not reflected")
	}
	if Hash64(fanout.KindHigh, 0, 16, []byte{1, 2, 3}) == a {
		t.Fatal("bit depth change not reflected")
	}
}

func TestFromPacketsSkipsParityAndSorts(t *testing.T) {
	segs := FromPackets(samplePackets())
	if len(segs) != 2 {
		t.Fatalf("segments %d, want 2 data segments", len(segs))
	}
	if segs[0].Seq != 0 || segs[1].Seq != 1 {
		t.Fatalf("not sorted: %+v", segs)
	}
}

func TestCompareAndMatchRate(t *testing.T) {
	s := FromPackets(samplePackets())
	if rate := MatchRate(s, s); rate != 1 {
		t.Fatalf("identical sets matched at %v", rate)
	}
	changed := append([]Segment(nil), s...)
	changed[1].Hash ^= 0xff
	if rate := MatchRate(s, changed); rate != 0.5 {
		t.Fatalf("one mismatch matched at %v", rate)
	}
	if idx := FirstMismatch(s, changed); idx != 1 {
		t.Fatalf("first mismatch at %d", idx)
	}
	shorter := s[:1]
	if rate := MatchRate(s, shorter); rate != 0.5 {
		t.Fatalf("length mismatch matched at %v", rate)
	}
	if MatchRate(nil, nil) != 1 {
		t.Fatal("two empty sets must match")
	}
}

func TestManifestWritesOneHashLinePerSegment(t *testing.T) {
	segs := FromPackets(samplePackets())
	dir := t.TempDir()
	path := filepath.Join(dir, "segments.tsv")
	m := NewManifest(segs)
	if m.Rows() != 2 {
		t.Fatalf("rows %d", m.Rows())
	}
	if err := m.Write(path); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if len(lines) != 2 {
		t.Fatalf("%d lines, want 2", len(lines))
	}
	fields := strings.Split(lines[0], "\t")
	if len(fields) != 6 {
		t.Fatalf("fields %d: %q", len(fields), lines[0])
	}
	if fields[0] != "high" || fields[1] != "0" {
		t.Fatalf("unexpected first row %q", lines[0])
	}
	if h := fields[5]; len(h) != 16 {
		t.Fatalf("hash %q not 16 hex digits", h)
	}
}

func TestManifestWriteIsDeterministic(t *testing.T) {
	segs := FromPackets(samplePackets())
	dir := t.TempDir()
	a := filepath.Join(dir, "a.tsv")
	b := filepath.Join(dir, "b.tsv")
	if err := NewManifest(segs).Write(a); err != nil {
		t.Fatal(err)
	}
	if err := NewManifest(segs).Write(b); err != nil {
		t.Fatal(err)
	}
	ba, _ := os.ReadFile(a)
	bb, _ := os.ReadFile(b)
	if string(ba) != string(bb) {
		t.Fatal("manifest output is not reproducible")
	}
}

func TestManifestRejectsUnsafePaths(t *testing.T) {
	segs := FromPackets(samplePackets())
	dir := t.TempDir()
	cases := []string{
		"",
		filepath.Join(dir, "missing", "x.tsv"),
		dir, // a directory, not a file
	}
	for _, p := range cases {
		err := NewManifest(segs).Write(p)
		if err == nil || fault.ExitCode(err) != 2 {
			t.Fatalf("path %q: want usage error, got %v", p, err)
		}
	}
}
