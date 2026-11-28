// Package index implements the local archival index and its recovery
// checkpoints. Events are admitted in fixed-size chunks; only a chunk whose
// data file and checksum are both durably written and recorded by the state
// file is recoverable. A half-written chunk rolls back to the last checkpoint.
package index

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"archivist/internal/model"
)

// Layout inside the work directory.
const (
	IndexDirName   = "index"
	stateFileName  = "state.json"
	chunkPrefix    = "chunk-"
	chunkSuffix    = ".json"
	checksumSuffix = ".sha256"
	partialSuffix  = ".partial"
	indexVersion   = 1
)

var (
	// ErrDigestMismatch reports an index built from a different source set.
	ErrDigestMismatch = errors.New("index: source digest mismatch")
	// ErrBatchTooLarge reports a batch exceeding the configured chunk size.
	ErrBatchTooLarge = errors.New("index: batch larger than chunk")
	// ErrClosed reports use of a closed store.
	ErrClosed = errors.New("index: store closed")
	// ErrCorruptChunk reports a chunk failing its checksum.
	ErrCorruptChunk = errors.New("index: chunk checksum mismatch")
	// ErrInvalidChunkSize reports a non-positive chunk geometry.
	ErrInvalidChunkSize = errors.New("index: invalid chunk size")
	// ErrInvalidEvent reports an event without a key.
	ErrInvalidEvent = errors.New("index: event missing key")
)

// State is the durable checkpoint committed after each chunk.
type State struct {
	Version         int    `json:"version"`
	SourceDigest    string `json:"source_digest"`
	ChunkEvents     int    `json:"chunk_events"`
	CommittedChunks int    `json:"committed_chunks"`
	TotalEvents     int    `json:"total_events"`
	EventDigest     string `json:"event_digest"`
	Complete        bool   `json:"complete"`
}

// OpenResult describes how Open reconciled the existing index.
type OpenResult struct {
	State          State
	Rebuilt        bool // index discarded and rebuilt from source
	RolledBack     int  // chunks discarded back to the last checkpoint
	DuplicatesSeen int  // duplicate keys rejected while replaying committed chunks
}

// Store is an append-only, chunked index on local disk.
type Store struct {
	dir      string
	state    State
	events   []model.Event
	seen     map[string]struct{}
	closed   bool
	isNew    bool
	unlock   func()
	openInfo OpenResult
}

func indexPath(work string) string { return filepath.Join(work, IndexDirName) }

func chunkName(seq int) string {
	return fmt.Sprintf("%s%06d%s", chunkPrefix, seq, chunkSuffix)
}

func checksumName(seq int) string {
	return fmt.Sprintf("%s%06d%s%s", chunkPrefix, seq, chunkSuffix, checksumSuffix)
}

func chunkPath(work string, seq int) string {
	return filepath.Join(indexPath(work), chunkName(seq))
}

func checksumPath(work string, seq int) string {
	return filepath.Join(indexPath(work), checksumName(seq))
}

// Chunk is the serialized payload of one committed chunk.
type Chunk struct {
	Version int           `json:"version"`
	Seq     int           `json:"seq"`
	Events  []model.Event `json:"events"`
}

// Open loads or initializes the index under work. When sourceDigest differs
// from the stored digest, or the index version is unknown, the index is rebuilt
// from source (its chunk files are removed). Uncommitted or corrupt chunks are
// rolled back to the last verified checkpoint.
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

func (s *Store) work() string { return filepath.Dir(s.dir) }

// State returns a copy of the current checkpoint.
func (s *Store) State() State { return s.state }

// OpenInfo returns how the store was reconciled at open.
func (s *Store) OpenInfo() OpenResult { return s.openInfo }

// Events returns committed events in admission order.
func (s *Store) Events() []model.Event {
	out := make([]model.Event, len(s.events))
	copy(out, s.events)
	return out
}

// Len returns the number of committed events.
func (s *Store) Len() int { return len(s.events) }

// Add admits a batch as one chunk. The batch must not exceed the chunk size.
// Duplicate keys already in the index are rejected and counted; a batch that is
// entirely duplicate admits nothing but still reports success.
func (s *Store) Add(batch []model.Event) (duplicates int, err error) {
	if s.closed {
		return 0, ErrClosed
	}
	if len(batch) > s.state.ChunkEvents {
		return 0, fmt.Errorf("%w: %d > %d", ErrBatchTooLarge, len(batch), s.state.ChunkEvents)
	}
	if len(batch) == 0 {
		return 0, nil
	}
	accepted := make([]model.Event, 0, len(batch))
	local := make(map[string]struct{}, len(batch))
	for _, ev := range batch {
		if ev.Key == "" {
			return 0, fmt.Errorf("%w: event without key", ErrInvalidEvent)
		}
		if _, exists := s.seen[ev.Key]; exists {
			duplicates++
			continue
		}
		if _, exists := local[ev.Key]; exists {
			duplicates++
			continue
		}
		local[ev.Key] = struct{}{}
		accepted = append(accepted, ev)
	}
	if len(accepted) == 0 {
		return duplicates, nil
	}
	seq := s.state.CommittedChunks
	if err := writeChunk(s.work(), seq, accepted); err != nil {
		return duplicates, err
	}
	// Commit the checkpoint only after the chunk and its checksum are durable.
	s.state.CommittedChunks = seq + 1
	s.state.TotalEvents += len(accepted)
	s.events = append(s.events, accepted...)
	s.state.EventDigest = digestEvents(s.events)
	if err := s.persistState(); err != nil {
		// A failed checkpoint never exposes the chunk; drop it so a later open
		// rolls back cleanly.
		_ = os.Remove(chunkPath(s.work(), seq))
		_ = os.Remove(checksumPath(s.work(), seq))
		s.state.CommittedChunks = seq
		s.state.TotalEvents -= len(accepted)
		s.events = s.events[:len(s.events)-len(accepted)]
		s.state.EventDigest = digestEvents(s.events)
		return duplicates, err
	}
	for _, ev := range accepted {
		s.seen[ev.Key] = struct{}{}
	}
	return duplicates, nil
}

// MarkComplete records that all source events have been admitted.
func (s *Store) MarkComplete() error {
	if s.closed {
		return ErrClosed
	}
	s.state.Complete = true
	return s.persistState()
}

// Close releases the store and its writer lock. It is idempotent.
func (s *Store) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	if s.unlock != nil {
		s.unlock()
		s.unlock = nil
	}
	return nil
}

// WritePartialChunk simulates an interrupted write: it leaves a truncated
// chunk file without a checksum. A later Open rolls it back.
func WritePartialChunk(work string, seq int, events []model.Event) error {
	dir := indexPath(work)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	chunk := Chunk{Version: indexVersion, Seq: seq, Events: events}
	data, err := json.Marshal(chunk)
	if err != nil {
		return err
	}
	half := data[:len(data)/2]
	path := chunkPath(work, seq) + partialSuffix
	return os.WriteFile(path, half, 0o644)
}

func alignChunkSize(name string) bool { return strings.HasSuffix(name, chunkSuffix) }

// SortedChunkNames lists committed chunk file names for auditing.
func SortedChunkNames(work string) ([]string, error) {
	entries, err := os.ReadDir(indexPath(work))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if alignChunkSize(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func digestEvents(events []model.Event) string {
	h := sha256.New()
	for _, ev := range events {
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00%s\x00", ev.Key, ev.Range.Start, ev.Range.End, ev.Text)
	}
	return hex.EncodeToString(h.Sum(nil))
}
