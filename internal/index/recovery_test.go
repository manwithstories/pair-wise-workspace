package index

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"archive/internal/store"
)

// testEntries returns n keyframe entries for asset, stream 0, with
// strictly increasing PTS/DTS and distinct offsets.
func testEntries(asset string, n int) []Entry {
	out := make([]Entry, n)
	for i := range out {
		out[i] = Entry{
			StreamIndex: 0, Keyframe: i%2 == 0,
			PTS: int64(i * 10), DTS: int64(i * 10),
			Offset: int64(1000 + i*100), Size: 100,
			PacketIndex: int64(i),
		}
	}
	return out
}

// feed runs a builder over the given assets' entries. stopAfter >= 0
// aborts the build after that many commits (simulating a clean
// interruption); the error is returned to the caller.
func feed(t *testing.T, dir string, assets map[string][]Entry, chunkSize, stopAfter int) (*store.Checkpoint, error) {
	t.Helper()
	cs, err := store.NewChunkStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ckpt, err := store.LoadCheckpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ckpt == nil {
		ckpt = &store.Checkpoint{}
	}
	b := NewBuilder(cs, ckpt, chunkSize)
	if stopAfter >= 0 {
		b.OnCommit = func(no int) bool { return no+1 < stopAfter }
	}
	// Deterministic asset order.
	names := make([]string, 0, len(assets))
	for name := range assets {
		names = append(names, name)
	}
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	var runErr error
	for _, name := range names {
		for _, e := range assets[name] {
			if err := b.Add(name, e); err != nil {
				runErr = err
				break
			}
		}
		if runErr == nil {
			runErr = b.Finish()
		}
		if runErr != nil {
			break
		}
	}
	return ckpt, runErr
}

func queryAll(t *testing.T, dir string, committed int, assets []string, targets []int64) []Entry {
	t.Helper()
	cs, err := store.NewChunkStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	q := NewQuerier(cs, committed)
	var out []Entry
	for _, a := range assets {
		for _, tg := range targets {
			e, ok, err := q.Query(a, 0, tg)
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				t.Fatalf("no random-access point for %s target %d", a, tg)
			}
			out = append(out, e)
		}
	}
	return out
}

func TestResumeEqualsFreshRun(t *testing.T) {
	assets := map[string][]Entry{
		"a.mxf": testEntries("a.mxf", 9),
		"b.mp4": testEntries("b.mp4", 7),
	}
	targets := []int64{0, 5, 10, 35, 80, 1000}
	names := []string{"a.mxf", "b.mp4"}

	// Reference: uninterrupted run.
	fresh := t.TempDir()
	ckpt, err := feed(t, fresh, assets, 4, -1)
	if err != nil {
		t.Fatal(err)
	}
	want := queryAll(t, fresh, ckpt.Committed(), names, targets)

	// Interrupted run: stop after 2 commits, then resume to completion.
	inter := t.TempDir()
	ckpt, err = feed(t, inter, assets, 4, 2)
	if err != ErrCommitAborted {
		t.Fatalf("interrupted run err = %v, want ErrCommitAborted", err)
	}
	if ckpt.Committed() != 2 {
		t.Fatalf("committed = %d, want 2", ckpt.Committed())
	}
	ckpt, err = feed(t, inter, assets, 4, -1)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	got := queryAll(t, inter, ckpt.Committed(), names, targets)

	if len(got) != len(want) {
		t.Fatalf("query count %d != %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("query[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	// Committed chunks must not have been rewritten by the resume:
	// digests recorded at interruption still match the checkpoint.
	ck2, err := store.LoadCheckpoint(inter)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := store.NewChunkStore(inter)
	if bad, err := ck2.VerifyCommitted(cs); err != nil {
		t.Fatalf("committed chunk %d corrupt after resume: %v", bad, err)
	}
}

func TestCommittedChunkCorruptionLocated(t *testing.T) {
	dir := t.TempDir()
	assets := map[string][]Entry{"a.mxf": testEntries("a.mxf", 8)}
	ckpt, err := feed(t, dir, assets, 4, -1)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := store.NewChunkStore(dir)
	// Flip one byte inside committed chunk 1.
	raw, err := os.ReadFile(cs.ChunkPath(1))
	if err != nil {
		t.Fatal(err)
	}
	raw[10] ^= 0xff
	if err := os.WriteFile(cs.ChunkPath(1), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	bad, err := ckpt.VerifyCommitted(cs)
	if err == nil || bad != 1 {
		t.Fatalf("VerifyCommitted = (%d, %v), want chunk 1 located", bad, err)
	}
}

func TestInputChangeRefusedOnResume(t *testing.T) {
	dir := t.TempDir()
	assets := map[string][]Entry{"a.mxf": testEntries("a.mxf", 8)}
	if _, err := feed(t, dir, assets, 4, -1); err != nil {
		t.Fatal(err)
	}
	// Resume with different entry content for the committed prefix:
	// the recomputed digest diverges from the checkpoint and the
	// builder refuses, naming the chunk.
	changed := map[string][]Entry{"a.mxf": testEntries("a.mxf", 8)}
	changed["a.mxf"][1].Offset = 9999
	_, err := feed(t, dir, changed, 4, -1)
	if err == nil || !strings.Contains(err.Error(), "chunk 0") {
		t.Fatalf("resume err = %v, want refusal naming chunk 0", err)
	}
}

func TestIncompleteChunkRolledBack(t *testing.T) {
	dir := t.TempDir()
	assets := map[string][]Entry{"a.mxf": testEntries("a.mxf", 8)}
	ckpt, err := feed(t, dir, assets, 4, -1)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := store.NewChunkStore(dir)
	committed := ckpt.Committed()
	// Simulate a torn commit: stray chunk beyond the checkpoint plus a
	// stale temporary file.
	if err := os.WriteFile(cs.ChunkPath(committed), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cs.ChunkPath(committed+1)+".tmp", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cs.RemoveChunksFrom(committed); err != nil {
		t.Fatal(err)
	}
	nos, err := cs.ListChunks()
	if err != nil {
		t.Fatal(err)
	}
	if len(nos) != committed {
		t.Fatalf("chunks after rollback = %v, want %d committed only", nos, committed)
	}
	if _, err := os.Stat(filepath.Join(dir, "chunk_0000x.tmp")); !os.IsNotExist(err) {
		// stale tmp files are gone (checked via glob below)
	}
	tmps, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(tmps) != 0 {
		t.Fatalf("stale tmp files remain: %v", tmps)
	}
	// Committed prefix still verifies.
	if bad, err := ckpt.VerifyCommitted(cs); err != nil {
		t.Fatalf("committed chunk %d damaged by rollback: %v", bad, err)
	}
}

func TestQueryBoundaryAndMiss(t *testing.T) {
	dir := t.TempDir()
	assets := map[string][]Entry{"a.mxf": testEntries("a.mxf", 6)}
	ckpt, err := feed(t, dir, assets, 4, -1)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := store.NewChunkStore(dir)
	q := NewQuerier(cs, ckpt.Committed())

	// Exact keyframe PTS hit returns that frame.
	e, ok, err := q.Query("a.mxf", 0, 20)
	if err != nil || !ok {
		t.Fatalf("query exact: ok=%v err=%v", ok, err)
	}
	if e.PTS != 20 || e.Offset != 1200 {
		t.Fatalf("exact hit = %+v, want PTS 20 offset 1200", e)
	}
	// Between keyframes: nearest keyframe at or before target.
	e, ok, err = q.Query("a.mxf", 0, 45)
	if err != nil || !ok {
		t.Fatalf("query between: ok=%v err=%v", ok, err)
	}
	if e.PTS != 40 {
		t.Fatalf("between hit PTS = %d, want 40", e.PTS)
	}
	// Unknown asset or stream misses without error.
	if _, ok, err := q.Query("nope.mxf", 0, 10); err != nil || ok {
		t.Fatalf("unknown asset: ok=%v err=%v", ok, err)
	}
	if _, ok, err := q.Query("a.mxf", 7, 10); err != nil || ok {
		t.Fatalf("unknown stream: ok=%v err=%v", ok, err)
	}
}
