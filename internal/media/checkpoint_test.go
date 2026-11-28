package media

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckpointCommitLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cp := NewCheckpoint(dir)
	if cp.Exists() {
		t.Fatal("fresh checkpoint must not exist")
	}
	state := CheckpointState{
		SchemaVersion: 1,
		TimeBaseUs:    1_000_000,
		InputDigests:  []SourceDigest{{Path: "a.mp4", SHA256: "aaa", Size: 10}},
		CommittedIDs:  []string{"z", "a", "m"},
	}
	if err := cp.Commit(state); err != nil {
		t.Fatal(err)
	}
	loaded, err := cp.Load()
	if err != nil {
		t.Fatal(err)
	}
	// IDs must be persisted sorted for deterministic re-serialization.
	want := []string{"a", "m", "z"}
	for i, id := range loaded.CommittedIDs {
		if id != want[i] {
			t.Fatalf("committed ids = %v, want %v", loaded.CommittedIDs, want)
		}
	}
	if loaded.Checksum == "" {
		t.Fatal("checksum not embedded")
	}
}

func TestCheckpointResumeSkipsCommitted(t *testing.T) {
	state := CheckpointState{CommittedIDs: []string{"s0", "s1"}}
	if !state.IsCommitted("s1") || state.IsCommitted("s2") {
		t.Fatal("IsCommitted membership wrong")
	}
	next := state.MarkCommitted("s2")
	if len(next) != 3 {
		t.Fatal("MarkCommitted did not add id")
	}
	// Re-marking an existing id is idempotent.
	again := (&CheckpointState{CommittedIDs: next}).MarkCommitted("s2")
	if len(again) != 3 {
		t.Fatal("MarkCommitted must be idempotent")
	}
}

func TestCheckpointTamperRejected(t *testing.T) {
	dir := t.TempDir()
	cp := NewCheckpoint(dir)
	_ = cp.Commit(CheckpointState{CommittedIDs: []string{"s0"}, TimeBaseUs: 1})
	p := filepath.Join(dir, "checkpoint.json")
	raw, _ := os.ReadFile(p)
	tampered := append([]byte(nil), raw...)
	// The committed id "s0" appears in the body that the checksum covers;
	// the checksum is hex-only so this byte cannot belong to that field.
	marker := []byte("s0")
	pos := bytesIndex(tampered, marker)
	if pos < 0 {
		t.Fatal("could not locate committed id in checkpoint")
	}
	tampered[pos] = 'X'
	if err := os.WriteFile(p, tampered, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.Load(); err == nil {
		t.Fatal("tampered checkpoint must fail verification")
	} else if se, ok := AsError(err); !ok || se.Kind != KindSourceMismatch {
		t.Fatalf("expected source mismatch, got %v", err)
	}
}

func TestCheckpointInputsMatch(t *testing.T) {
	state := CheckpointState{InputDigests: []SourceDigest{
		{Path: "b.mp4", SHA256: "2"},
		{Path: "a.mp4", SHA256: "1"},
	}}
	same := []SourceDigest{
		{Path: "a.mp4", SHA256: "1"},
		{Path: "b.mp4", SHA256: "2"},
	}
	changed := []SourceDigest{{Path: "a.mp4", SHA256: "9"}}
	if !state.InputsMatch(same) {
		t.Fatal("same inputs in different order should match")
	}
	if state.InputsMatch(changed) {
		t.Fatal("changed inputs must invalidate resume")
	}
}

func TestCheckpointMissingReturnsNil(t *testing.T) {
	cp := NewCheckpoint(t.TempDir())
	s, err := cp.Load()
	if err != nil || s != nil {
		t.Fatalf("missing checkpoint = (%v,%v), want (nil,nil)", s, err)
	}
}

func bytesIndex(b, sub []byte) int {
	for i := 0; i+len(sub) <= len(b); i++ {
		match := true
		for j := range sub {
			if b[i+j] != sub[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
