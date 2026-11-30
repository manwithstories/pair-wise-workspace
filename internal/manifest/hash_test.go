package manifest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHashBytesDeterministic(t *testing.T) {
	a := HashBytes([]byte("hello"))
	b := HashBytes([]byte("hello"))
	if a != b {
		t.Fatal("hash not deterministic")
	}
	if len(a) != 64 {
		t.Fatalf("hash length = %d", len(a))
	}
	if HashBytes([]byte("hello!")) == a {
		t.Fatal("hash collision on different data")
	}
}

func TestManifestDigestStableAcrossOrder(t *testing.T) {
	m1 := New("demo", 71)
	m1.AddInput("b.srt", []byte("second"))
	m1.AddInput("a.ts", []byte("first"))
	m2 := New("demo", 71)
	m2.AddInput("a.ts", []byte("first"))
	m2.AddInput("b.srt", []byte("second"))
	if m1.InputHash != m2.InputHash {
		t.Fatalf("input hash depends on insertion order: %s vs %s", m1.InputHash, m2.InputHash)
	}
}

func TestManifestDigestChangesWithData(t *testing.T) {
	m1 := New("demo", 71)
	m1.AddInput("a.ts", []byte("first"))
	m2 := New("demo", 71)
	m2.AddInput("a.ts", []byte("changed"))
	if m1.InputHash == m2.InputHash {
		t.Fatal("digest ignored data change")
	}
	// Names matter too.
	m3 := New("demo", 71)
	m3.AddInput("b.ts", []byte("first"))
	if m3.InputHash == m1.InputHash {
		t.Fatal("digest ignored file rename")
	}
}

func TestOutputHashIndependentOfInputHash(t *testing.T) {
	m := New("demo", 71)
	m.AddInput("a.ts", []byte("in"))
	m.AddOutput("out.ts", []byte("out"))
	if m.InputHash == m.OutputHash {
		t.Fatal("input and output digests collide")
	}
	if m.OutputHash == "" || m.InputHash == "" {
		t.Fatal("digests not populated")
	}
}

func TestJSONRoundTrip(t *testing.T) {
	m := New("demo", 71)
	m.AddInput("a.ts", []byte("in"))
	m.AddOutput("out.ts", []byte("out"))
	m.Drift = append(m.Drift, DriftRecord{StartTick: 0, EndTick: 90000, PPMActual: 250, PPMApplied: -250})
	m.Gaps = append(m.Gaps, GapRecord{PID: 0x100, Missing: 1, First: 42, Last: 42})
	m.Note("recovered 99%%")
	data, err := m.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(data, []byte("\n")) {
		t.Fatal("JSON must end with newline")
	}
	var back Manifest
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.InputHash != m.InputHash || back.OutputHash != m.OutputHash {
		t.Fatal("round trip lost digests")
	}
	if back.Seed != 71 || back.Command != "demo" {
		t.Fatalf("round trip lost header: %+v", back)
	}
	if len(back.Drift) != 1 || back.Drift[0].PPMApplied != -250 {
		t.Fatalf("drift round trip: %+v", back.Drift)
	}
	if !strings.Contains(string(data), "\"first\"") && !strings.Contains(string(data), "\"missing\"") {
		// sanity that gap fields are present
		if !strings.Contains(string(data), "gap") && !strings.Contains(string(data), "\"gaps\"") {
			t.Fatalf("gaps missing from json: %s", data)
		}
	}
}

func TestRepeatedManifestByteIdentical(t *testing.T) {
	build := func() []byte {
		m := New("demo", 71)
		m.AddInput("a.ts", []byte("in"))
		m.AddInput("b.vtt", []byte("subs"))
		m.AddOutput("out.ts", []byte("out"))
		m.Drift = append(m.Drift, DriftRecord{StartTick: 0, EndTick: 90000, PPMActual: 250})
		data, _ := m.JSON()
		return data
	}
	if !bytes.Equal(build(), build()) {
		t.Fatal("manifest JSON not byte-identical across runs")
	}
}

func TestAddOutputFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.bin")
	if err := os.WriteFile(path, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New("demo", 1)
	if err := m.AddOutputFile("out.bin", path); err != nil {
		t.Fatal(err)
	}
	if m.OutputHash != HashBytes([]byte("payload")) {
		// single-entry combine wraps the digest; compare entry instead.
		if len(m.Outputs) != 1 || m.Outputs[0].SHA256 != HashBytes([]byte("payload")) {
			t.Fatalf("output entry = %+v", m.Outputs)
		}
	}
	if m.Outputs[0].Bytes != 7 {
		t.Fatalf("bytes = %d", m.Outputs[0].Bytes)
	}
	if err := m.AddOutputFile("missing", filepath.Join(dir, "nope")); err == nil {
		t.Fatal("expected missing file error")
	}
}

func TestWriteFile(t *testing.T) {
	dir := t.TempDir()
	m := New("demo", 71)
	m.AddInput("a.ts", []byte("in"))
	path, err := m.WriteFile(filepath.Join(dir, "sub"), "manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 || !bytes.Contains(data, []byte("\"input_sha256\"")) {
		t.Fatalf("manifest content = %s", data)
	}
}

func TestHashReader(t *testing.T) {
	digest, n, err := HashReader(bytes.NewReader([]byte("stream")))
	if err != nil {
		t.Fatal(err)
	}
	if n != 6 || digest != HashBytes([]byte("stream")) {
		t.Fatalf("digest=%s n=%d", digest, n)
	}
}
