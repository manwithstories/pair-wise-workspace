package index

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"archivist/internal/model"
)

func Open(work, sourceDigest string, chunkEvents int) (*Store, error) {
	return open(work, sourceDigest, chunkEvents, defaultLockTimeout)
}

// defaultLockTimeout bounds how long Open waits for a concurrent writer.
const defaultLockTimeout = 2 * time.Second

// open is the lock-aware implementation behind Open.
func open(work, sourceDigest string, chunkEvents int, lockTimeout time.Duration) (*Store, error) {
	if chunkEvents <= 0 {
		return nil, fmt.Errorf("%w: chunk size %d", ErrInvalidChunkSize, chunkEvents)
	}
	dir := indexPath(work)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create index dir: %w", err)
	}
	unlock, err := acquireLock(dir, lockTimeout)
	if err != nil {
		return nil, err
	}
	s := &Store{dir: dir, seen: make(map[string]struct{}), unlock: unlock}
	st, err := readState(work)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.state = State{Version: indexVersion, SourceDigest: sourceDigest, ChunkEvents: chunkEvents}
		s.isNew = true
		return s, s.persistState()
	case err != nil:
		// An unreadable state cannot be trusted; rebuild from source.
		s.openInfo.Rebuilt = true
		if rerr := removeChunks(work); rerr != nil {
			return nil, rerr
		}
		s.state = State{Version: indexVersion, SourceDigest: sourceDigest, ChunkEvents: chunkEvents}
		return s, s.persistState()
	}
	if st.Version != indexVersion || st.SourceDigest != sourceDigest {
		s.openInfo.Rebuilt = true
		if err := removeChunks(work); err != nil {
			return nil, err
		}
		s.state = State{Version: indexVersion, SourceDigest: sourceDigest, ChunkEvents: chunkEvents}
		return s, s.persistState()
	}
	s.state = st
	if s.state.ChunkEvents != chunkEvents {
		// Chunk geometry is part of the checkpoint; changing it mid-run would
		// invalidate sequence boundaries, so rebuild from source.
		s.openInfo.Rebuilt = true
		if err := removeChunks(work); err != nil {
			return nil, err
		}
		s.state = State{Version: indexVersion, SourceDigest: sourceDigest, ChunkEvents: chunkEvents}
		return s, s.persistState()
	}
	if err := s.reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// reload replays committed chunks. A chunk that fails verification truncates
// the committed prefix at the last good checkpoint.
func (s *Store) reload() error {
	committed := s.state.CommittedChunks
	var events []model.Event
	seen := make(map[string]struct{})
	dup := 0
	good := 0
	for seq := 0; seq < committed; seq++ {
		chunk, err := readChunk(s.work(), seq)
		if err != nil {
			s.openInfo.RolledBack = committed - seq
			break
		}
		for _, ev := range chunk.Events {
			if _, exists := seen[ev.Key]; exists {
				dup++
				continue
			}
			seen[ev.Key] = struct{}{}
			events = append(events, ev)
		}
		good++
	}
	if good < committed {
		// Roll the checkpoint back to the last fully verified chunk.
		s.state.CommittedChunks = good
		s.state.TotalEvents = len(events)
		s.state.EventDigest = digestEvents(events)
		if err := s.persistState(); err != nil {
			return err
		}
	}
	// Remove any chunk files at or beyond the committed prefix: these are
	// uncommitted writes from an interrupted run.
	if err := s.removeChunksFrom(good); err != nil {
		return err
	}
	s.events = events
	s.seen = seen
	s.openInfo.DuplicatesSeen = dup
	s.openInfo.State = s.state
	return nil
}

// removeChunksFrom deletes chunk and partial files with seq >= from.
func (s *Store) removeChunksFrom(from int) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		seq, ok := parseChunkSeq(e.Name())
		if !ok || seq < from {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func parseChunkSeq(name string) (int, bool) {
	if !strings.HasPrefix(name, chunkPrefix) {
		return 0, false
	}
	rest := name[len(chunkPrefix):]
	// Accept both "<seq>.json", "<seq>.json.sha256" and "<seq>.json.partial".
	for _, suffix := range []string{chunkSuffix + checksumSuffix, chunkSuffix + partialSuffix, chunkSuffix} {
		if strings.HasSuffix(rest, suffix) {
			digits := strings.TrimSuffix(rest, suffix)
			n, err := strconv.Atoi(digits)
			if err != nil || n < 0 {
				return 0, false
			}
			return n, true
		}
	}
	return 0, false
}

func removeChunks(work string) error {
	dir := indexPath(work)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if _, ok := parseChunkSeq(e.Name()); !ok {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
