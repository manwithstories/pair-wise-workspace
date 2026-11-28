package index

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"archivist/internal/clock"
	"archivist/internal/model"
)

func mkEvents(n int, prefix string) []model.Event {
	out := make([]model.Event, n)
	for i := 0; i < n; i++ {
		r := clock.Range{Start: clock.Ticks(i * 90), End: clock.Ticks(i*90 + 90)}
		out[i] = model.Event{
			Key:   model.NewKey("d", "subs:main", model.TypeSubtitle, r),
			Track: "subs:main",
			Type:  model.TypeSubtitle,
			Range: r,
			Text:  prefix,
			File:  "subs.vtt",
		}
	}
	return out
}

func openStore(t *testing.T, work string) *Store {
	t.Helper()
	s, err := Open(work, "sha256:source-a", 4)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestAddChunksAndReload(t *testing.T) {
	work := t.TempDir()
	s := openStore(t, work)
	evs := mkEvents(10, "x")
	for i := 0; i < 10; i += 2 {
		if _, err := s.Add(evs[i : i+2]); err != nil {
			t.Fatalf("add: %v", err)
		}
	}
	st := s.State()
	if st.CommittedChunks != 5 || st.TotalEvents != 10 {
		t.Fatalf("state %+v", st)
	}
	wantDigest := digestEvents(s.Events())
	if st.EventDigest != wantDigest {
		t.Fatalf("digest mismatch")
	}
	s.Close()

	re, err := Open(work, "sha256:source-a", 4)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer re.Close()
	if re.Len() != 10 {
		t.Fatalf("reloaded %d events", re.Len())
	}
	if re.State().EventDigest != wantDigest {
		t.Fatalf("reload digest changed")
	}
	if re.OpenInfo().RolledBack != 0 || re.OpenInfo().Rebuilt {
		t.Fatalf("unexpected reconciliation %+v", re.OpenInfo())
	}
}

func TestDuplicateRejectionAcrossRuns(t *testing.T) {
	work := t.TempDir()
	s := openStore(t, work)
	evs := mkEvents(4, "x")
	dup, err := s.Add(evs)
	if err != nil || dup != 0 {
		t.Fatalf("first add dup=%d err=%v", dup, err)
	}
	dup, err = s.Add(evs)
	if err != nil || dup != 4 {
		t.Fatalf("second add dup=%d err=%v", dup, err)
	}
	if s.Len() != 4 {
		t.Fatalf("len=%d", s.Len())
	}
	s.Close()

	re, err := Open(work, "sha256:source-a", 4)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	dup, err = re.Add(evs)
	if err != nil || dup != 4 || re.Len() != 4 {
		t.Fatalf("rerun dup=%d err=%v len=%d", dup, err, re.Len())
	}
}

func TestBatchTooLarge(t *testing.T) {
	s := openStore(t, t.TempDir())
	if _, err := s.Add(mkEvents(5, "x")); !errors.Is(err, ErrBatchTooLarge) {
		t.Fatalf("want ErrBatchTooLarge, got %v", err)
	}
	if _, err := s.Add(nil); err != nil {
		t.Fatalf("empty add: %v", err)
	}
	if _, err := s.Add([]model.Event{{Track: "t"}}); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("want key error, got %v", err)
	}
}

func TestHalfWrittenChunkRollsBack(t *testing.T) {
	work := t.TempDir()
	s := openStore(t, work)
	evs := mkEvents(8, "x")
	if _, err := s.Add(evs[:4]); err != nil {
		t.Fatal(err)
	}
	// Simulate an interrupted second chunk: a truncated body without checksum.
	if err := WritePartialChunk(work, 1, evs[4:]); err != nil {
		t.Fatal(err)
	}
	// A stale complete body from a crashed commit, no checksum sidecar.
	if err := os.WriteFile(chunkPath(work, 1), []byte(`{"version":1,"seq":1,"events":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st := s.State()
	if st.CommittedChunks != 1 || st.TotalEvents != 4 {
		t.Fatalf("checkpoint advanced past half write: %+v", st)
	}
	s.Close()

	re, err := Open(work, "sha256:source-a", 4)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if re.Len() != 4 || re.State().CommittedChunks != 1 {
		t.Fatalf("rollback failed: len=%d state=%+v", re.Len(), re.State())
	}
	// The uncommitted chunk files must be gone.
	for _, name := range []string{chunkName(1), checksumName(1), chunkName(1) + partialSuffix} {
		if _, err := os.Stat(filepath.Join(indexPath(work), name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived rollback", name)
		}
	}
}

func TestCorruptCommittedChunkRollsBack(t *testing.T) {
	work := t.TempDir()
	s := openStore(t, work)
	evs := mkEvents(8, "x")
	if _, err := s.Add(evs[:4]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(evs[4:]); err != nil {
		t.Fatal(err)
	}
	s.Close()
	// Corrupt the second chunk body after it was committed.
	if err := os.WriteFile(chunkPath(work, 1), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	re, err := Open(work, "sha256:source-a", 4)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if re.OpenInfo().RolledBack != 1 {
		t.Fatalf("rolled back %d", re.OpenInfo().RolledBack)
	}
	if re.Len() != 4 || re.State().CommittedChunks != 1 {
		t.Fatalf("len=%d state=%+v", re.Len(), re.State())
	}
}

func TestDigestMismatchRebuilds(t *testing.T) {
	work := t.TempDir()
	s := openStore(t, work)
	if _, err := s.Add(mkEvents(4, "x")); err != nil {
		t.Fatal(err)
	}
	s.Close()
	re, err := Open(work, "sha256:source-b", 4)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if !re.OpenInfo().Rebuilt || re.Len() != 0 {
		t.Fatalf("expected rebuild, got %+v len=%d", re.OpenInfo(), re.Len())
	}
	if re.State().SourceDigest != "sha256:source-b" {
		t.Fatalf("digest %q", re.State().SourceDigest)
	}
}

func TestChunkGeometryChangeRebuilds(t *testing.T) {
	work := t.TempDir()
	s := openStore(t, work)
	if _, err := s.Add(mkEvents(4, "x")); err != nil {
		t.Fatal(err)
	}
	s.Close()
	re, err := Open(work, "sha256:source-a", 8)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if !re.OpenInfo().Rebuilt || re.Len() != 0 {
		t.Fatalf("geometry change did not rebuild: %+v", re.OpenInfo())
	}
}

func TestUnreadableStateRebuilds(t *testing.T) {
	work := t.TempDir()
	s := openStore(t, work)
	if _, err := s.Add(mkEvents(4, "x")); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := os.WriteFile(filepath.Join(indexPath(work), stateFileName), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	re, err := Open(work, "sha256:source-a", 4)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if !re.OpenInfo().Rebuilt || re.Len() != 0 {
		t.Fatalf("unreadable state did not rebuild: %+v", re.OpenInfo())
	}
}

func TestBatchCheckpointDigestStable(t *testing.T) {
	work := t.TempDir()
	s := openStore(t, work)
	evs := mkEvents(8, "x")
	if _, err := s.Add(evs[:4]); err != nil {
		t.Fatal(err)
	}
	d1 := s.State().EventDigest
	if err := s.MarkComplete(); err != nil {
		t.Fatal(err)
	}
	s.Close()
	re, err := Open(work, "sha256:source-a", 4)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if re.State().EventDigest != d1 || !re.State().Complete {
		t.Fatalf("digest/complete not preserved: %+v", re.State())
	}
}

func TestOpenRejectsBadChunkSize(t *testing.T) {
	if _, err := Open(t.TempDir(), "d", 0); !errors.Is(err, ErrInvalidChunkSize) {
		t.Fatalf("got %v", err)
	}
}

func TestWriterLock(t *testing.T) {
	work := t.TempDir()
	s, err := Open(work, "sha256:a", 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(work, "sha256:a", 4, 20*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Fatalf("second writer got %v", err)
	}
	s.Close()
	// Closing releases the lock, so a new writer can open.
	s2, err := Open(work, "sha256:a", 4)
	if err != nil {
		t.Fatalf("reopen after close: %v", err)
	}
	s2.Close()
	// A stale lock left by a crashed writer is reclaimed after the timeout.
	if err := os.WriteFile(filepath.Join(indexPath(work), lockFileName), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(indexPath(work), lockFileName), old, old); err != nil {
		t.Fatal(err)
	}
	s3, err := open(work, "sha256:a", 4, 20*time.Millisecond)
	if err != nil {
		t.Fatalf("stale lock not reclaimed: %v", err)
	}
	s3.Close()
}

func TestAddOnClosedStore(t *testing.T) {
	s := openStore(t, t.TempDir())
	s.Close()
	if _, err := s.Add(mkEvents(1, "x")); !errors.Is(err, ErrClosed) {
		t.Fatalf("got %v", err)
	}
	if err := s.MarkComplete(); !errors.Is(err, ErrClosed) {
		t.Fatalf("got %v", err)
	}
}
