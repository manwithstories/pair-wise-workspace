package provenance

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mediasync/internal/cache"
	"mediasync/internal/model"
)

func TestRecordLifecycleAndDigest(t *testing.T) {
	r := New("run-42")
	r.Decision(DecisionFresh)
	r.AddInput(InputRef{
		Material: "show/id3.bin", Track: "id3",
		SourceHash:    cache.HashBytes([]byte("data")),
		OriginID:      "ws-1",
		ParserVersion: "id3/v1",
		TimebaseCfg:   "grid=90000",
		Bytes:         4,
		Ranges:        []model.ByteRange{{Offset: 0, Length: 4}},
	})
	r.AddStage(StageRecord{Name: model.StageParse, Status: "verified", OutputHash: "h1"})
	r.SetOutput("master.m3u8", "abcd")
	r.Finalize()

	if r.Digest == "" || len(r.Digest) != 64 {
		t.Fatalf("digest missing: %q", r.Digest)
	}
	// Recompute must be stable.
	if r.ComputeDigest() != r.Digest {
		t.Fatal("digest not reproducible")
	}
	// Mutating any field changes the digest.
	before := r.Digest
	r.RecoveryNote = "changed"
	if r.ComputeDigest() == before {
		t.Fatal("digest must change with content")
	}
}

func TestAddInputMergesRanges(t *testing.T) {
	r := New("run")
	ref := InputRef{Material: "f", Track: "id3", Ranges: []model.ByteRange{{Offset: 0, Length: 1}}}
	r.AddInput(ref)
	r.AddInput(InputRef{Material: "f", Track: "id3", Ranges: []model.ByteRange{{Offset: 1, Length: 2}}})
	r.AddInput(InputRef{Material: "g", Track: "id3", Ranges: nil})
	if len(r.Inputs) != 2 {
		t.Fatalf("inputs %d, want 2", len(r.Inputs))
	}
	if len(r.Inputs[0].Ranges) != 2 {
		t.Fatalf("ranges not merged: %+v", r.Inputs[0].Ranges)
	}
}

func TestVerifyAcceptsMatchingSources(t *testing.T) {
	dir := t.TempDir()
	mat := filepath.Join(dir, "id3.bin")
	content := []byte("source-bytes")
	if err := os.WriteFile(mat, content, 0o600); err != nil {
		t.Fatal(err)
	}
	r := New("run")
	r.AddInput(InputRef{Material: mat, Track: "id3", SourceHash: cache.HashBytes(content)})
	r.Finalize()
	err := r.Verify(func(name string) ([]byte, error) { return os.ReadFile(name) })
	if err != nil {
		t.Fatalf("matching sources must verify: %v", err)
	}
}

func TestVerifyRejectsChangedSource(t *testing.T) {
	dir := t.TempDir()
	mat := filepath.Join(dir, "id3.bin")
	if err := os.WriteFile(mat, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := New("run")
	r.AddInput(InputRef{Material: mat, Track: "id3", SourceHash: cache.HashBytes([]byte("original"))})
	r.Finalize()
	if err := os.WriteFile(mat, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := r.Verify(func(name string) ([]byte, error) { return os.ReadFile(name) })
	me, ok := model.AsError(err)
	if !ok || me.Code != model.ErrCodeHashMismatch || me.ExitCode() != 4 {
		t.Fatalf("got %v", err)
	}
	if me.Material != mat || me.Track != "id3" {
		t.Fatalf("error provenance wrong: %+v", me)
	}
}

func TestVerifyRejectsDigestTampering(t *testing.T) {
	r := New("run")
	r.Finalize()
	r.Digest = "00" // forge the stored digest
	err := r.Verify(func(string) ([]byte, error) { return nil, nil })
	var me *model.Error
	if !errors.As(err, &me) || me.Code != model.ErrCodeHashMismatch {
		t.Fatalf("got %v", err)
	}
}

func TestWriteLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prov.json")
	r := New("run-9")
	r.Decision(DecisionCacheHit)
	r.AddStage(StageRecord{Name: model.StageManifest, Status: "verified", OutputHash: "oh"})
	r.SetOutput("v1.m3u8", "ff")
	if err := r.Write(path); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunID != "run-9" || got.Digest == "" {
		t.Fatalf("loaded record wrong: %+v", got)
	}
	if len(got.Decisions) != 1 || got.Decisions[0] != DecisionCacheHit {
		t.Fatalf("decisions lost: %v", got.Decisions)
	}
	if got.Outputs["v1.m3u8"] != "ff" {
		t.Fatal("output digest lost")
	}
}
