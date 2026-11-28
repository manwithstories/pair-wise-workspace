// Package journal implements the write-ahead log for the archive pipeline.
//
// Every stage that produces an artifact appends a record carrying the input
// hashes it consumed, the source sample range it covered and the hash of the
// artifact it produced.  The log is append-only JSON lines with a sequence
// number, so a run interrupted between stages can be replayed from the last
// complete record or rolled back to the last committed stage.
package journal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/clearliu/archivectl/internal/fault"
)

// RecordVersion is the on-disk record schema version.
const RecordVersion = 1

// Record is one journal entry.
type Record struct {
	Version   int        `json:"version"`
	Seq       int        `json:"seq"`
	Stage     string     `json:"stage"`
	State     string     `json:"state"` // "prepared" | "committed" | "rolled_back"
	Inputs    []Input    `json:"inputs"`
	Range     Range      `json:"range"`
	Artifacts []Artifact `json:"artifacts,omitempty"`
	Note      string     `json:"note,omitempty"`
	// RefSeq is set on rolled_back records to name the prepared record that
	// was abandoned, so replay can distinguish a live prepared stage from an
	// abandoned one in the append-only log.
	RefSeq int `json:"ref_seq,omitempty"`
}

// Input is an upstream artifact identified by hash.
type Input struct {
	Name string `json:"name"`
	SHA  string `json:"sha256"`
}

// Range is the source sample frame range a record covers.
type Range struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// Len returns the frame count.
func (r Range) Len() int64 { return r.End - r.Start }

// Artifact is a file produced by a stage.
type Artifact struct {
	Path  string `json:"path"`
	SHA   string `json:"sha256"`
	Bytes int64  `json:"bytes"`
}

// Log is an append-only journal bound to a single file.
type Log struct {
	mu      sync.Mutex
	path    string
	f       *os.File
	records []Record
	seq     int
	dirFS   string
}

// Open opens (or creates) the journal at path and replays existing records.
// A torn trailing line (as left by an interrupted write) is truncated so the
// next append starts from a complete record boundary.
func Open(path string) (*Log, error) {
	records, validBytes, err := replay(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("create journal dir: %v", err))
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("open journal %s: %v", path, err))
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("stat journal %s: %v", path, err))
	}
	if st.Size() > int64(validBytes) {
		// Drop the torn tail so the file ends on a record boundary.
		if err := f.Truncate(int64(validBytes)); err != nil {
			f.Close()
			return nil, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("truncate torn journal: %v", err))
		}
	}
	if _, err := f.Seek(int64(validBytes), 0); err != nil {
		f.Close()
		return nil, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("seek journal end: %v", err))
	}
	seq := 0
	if len(records) > 0 {
		seq = records[len(records)-1].Seq
	}
	return &Log{path: path, f: f, records: records, seq: seq}, nil
}

// replay reads the journal, stopping at the first incomplete or malformed
// line and returning how many bytes of valid records precede it.
func replay(path string) ([]Record, int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("read journal %s: %v", path, err))
	}
	var records []Record
	valid := 0
	offset := 0
	for offset < len(raw) {
		nl := -1
		for i := offset; i < len(raw); i++ {
			if raw[i] == '\n' {
				nl = i
				break
			}
		}
		if nl < 0 {
			break // torn final line without newline
		}
		line := raw[offset:nl]
		var r Record
		if err := json.Unmarshal(line, &r); err != nil || r.Version != RecordVersion {
			break
		}
		records = append(records, r)
		offset = nl + 1
		valid = offset
	}
	// Reject a replayed log whose sequence numbers are not strictly increasing
	// from 1, which signals corruption rather than a clean interruption.
	for i, r := range records {
		if r.Seq != i+1 {
			return nil, 0, fault.Formatf("journal", "journal %s is corrupt: record %d has seq %d", path, i, r.Seq)
		}
	}
	return records, valid, nil
}

// Append writes a record, assigning the next sequence number, and fsyncs it.
func (l *Log) Append(r Record) (Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	r.Version = RecordVersion
	r.Seq = l.seq
	if err := r.validate(); err != nil {
		l.seq--
		return Record{}, err
	}
	line, err := json.Marshal(r)
	if err != nil {
		l.seq--
		return Record{}, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("encode record: %v", err))
	}
	line = append(line, '\n')
	if _, err := l.f.Write(line); err != nil {
		l.seq--
		return Record{}, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("write record: %v", err))
	}
	if err := l.f.Sync(); err != nil {
		return Record{}, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("sync record: %v", err))
	}
	l.records = append(l.records, r)
	return r, nil
}

func (r Record) validate() error {
	if r.Stage == "" {
		return fault.Formatf("journal", "record seq %d has no stage", r.Seq)
	}
	switch r.State {
	case "prepared", "committed", "rolled_back":
	default:
		return fault.Formatf("journal", "record seq %d has invalid state %q", r.Seq, r.State)
	}
	if r.Range.Start < 0 || r.Range.End < r.Range.Start {
		return fault.Formatf("journal", "record seq %d has invalid range [%d,%d)", r.Seq, r.Range.Start, r.Range.End)
	}
	for _, in := range r.Inputs {
		if !validSHA(in.SHA) {
			return fault.Formatf("journal", "record seq %d input %q has invalid sha256", r.Seq, in.Name)
		}
	}
	for _, a := range r.Artifacts {
		if !validSHA(a.SHA) {
			return fault.Formatf("journal", "record seq %d artifact %q has invalid sha256", r.Seq, a.Path)
		}
	}
	return nil
}

func validSHA(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Records returns a copy of every replayed and appended record.
func (l *Log) Records() []Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Record, len(l.records))
	copy(out, l.records)
	return out
}

// Path returns the journal file path.
func (l *Log) Path() string { return l.path }

// LastPrepared returns the highest-sequence record still in the prepared
// state, which is the stage a resume would replay.  It returns false when the
// journal ends cleanly on a committed (or empty) record.
func (l *Log) LastPrepared() (Record, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rolledBack := map[int]bool{}
	for _, r := range l.records {
		if r.State == "rolled_back" && r.RefSeq > 0 {
			rolledBack[r.RefSeq] = true
		}
	}
	for i := len(l.records) - 1; i >= 0; i-- {
		r := l.records[i]
		if r.State == "prepared" && !rolledBack[r.Seq] {
			return r, true
		}
	}
	return Record{}, false
}

// LastCommitted returns the highest-sequence committed record.
func (l *Log) LastCommitted() (Record, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.records) - 1; i >= 0; i-- {
		if l.records[i].State == "committed" {
			return l.records[i], true
		}
	}
	return Record{}, false
}

// RollbackTo marks every prepared record with seq > seq as rolled_back and
// returns them.  It is used when a resumed run decides the prepared stage
// must be redone.  The journal itself is append-only: rollback is recorded,
// never erased.
func (l *Log) RollbackTo(seq int) ([]Record, error) {
	l.mu.Lock()
	var pending []Record
	for _, r := range l.records {
		if r.Seq > seq && r.State == "prepared" {
			pending = append(pending, r)
		}
	}
	l.mu.Unlock()
	var out []Record
	for _, p := range pending {
		p.RefSeq = p.Seq
		p.Seq = 0
		p.State = "rolled_back"
		rec, err := l.Append(p)
		if err != nil {
			return out, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// Close flushes and closes the underlying file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// HashFile streams a file through SHA-256 for artifact hashing.
func HashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("open %s: %v", path, err))
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, fault.New(fault.KindUnknown, "journal", fmt.Sprintf("hash %s: %v", path, err))
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Summary renders a one-line digest of the journal for terminal output.
func (l *Log) Summary() string {
	recs := l.Records()
	states := map[string]int{}
	for _, r := range recs {
		states[r.State]++
	}
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, states[k]))
	}
	return fmt.Sprintf("records=%d %s", len(recs), strings.Join(parts, " "))
}
