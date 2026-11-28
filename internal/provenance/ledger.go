// Package provenance records the chain from an indexed event back to the
// exact input bytes, the anchor interval used, and the applied correction.
package provenance

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"metaflow/internal/index"
	"metaflow/internal/model"
)

// LedgerName is the per-work provenance log.
const LedgerName = "provenance.log"

// Entry is one durable provenance record. It is appended when an event is
// committed to a page, before the checkpoint advances.
type Entry struct {
	TrackID      int    `json:"track_id"`
	Seq          int64  `json:"seq"`
	TimeNs       int64  `json:"time_ns"`
	SourceOffset int64  `json:"source_offset"`
	SourceEnd    int64  `json:"source_end"`
	SourceDigest string `json:"source_sha256"`
	AnchorSeg    int    `json:"anchor_segment"`
	CorrectionNs int64  `json:"correction_ns"`
}

// Ledger appends JSONL provenance entries.
type Ledger struct {
	f   *os.File
	buf *bufio.Writer
}

// Create truncates and opens the ledger at dir.
func Create(dir string) (*Ledger, error) {
	f, err := os.OpenFile(filepath.Join(dir, LedgerName), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &Ledger{f: f, buf: bufio.NewWriterSize(f, 32*1024)}, nil
}

// Open appends to an existing ledger, creating it when absent.
func Open(dir string) (*Ledger, error) {
	f, err := os.OpenFile(filepath.Join(dir, LedgerName), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &Ledger{f: f, buf: bufio.NewWriterSize(f, 32*1024)}, nil
}

// Append records one entry.
func (l *Ledger) Append(ev model.Event) error {
	e := Entry{
		TrackID:      ev.TrackID,
		Seq:          ev.Seq,
		TimeNs:       ev.TimeNs,
		SourceOffset: ev.SourceOffset,
		SourceEnd:    ev.SourceEnd,
		SourceDigest: hex.EncodeToString(ev.SourceDigest[:]),
		AnchorSeg:    ev.AnchorSeg,
		CorrectionNs: ev.CorrectionNs,
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err := l.buf.Write(line); err != nil {
		return err
	}
	return l.buf.WriteByte('\n')
}

// Sync flushes buffered entries to disk.
func (l *Ledger) Sync() error {
	if err := l.buf.Flush(); err != nil {
		return err
	}
	return l.f.Sync()
}

// Close flushes and closes the ledger.
func (l *Ledger) Close() error {
	if err := l.buf.Flush(); err != nil {
		l.f.Close()
		return err
	}
	return l.f.Close()
}

// Count returns the number of entries in a ledger directory.
func Count(dir string) (int, error) {
	f, err := os.Open(filepath.Join(dir, LedgerName))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	n := 0
	for sc.Scan() {
		if len(sc.Bytes()) > 0 {
			n++
		}
	}
	return n, sc.Err()
}

// rollingDigest folds committed events into a single deterministic digest.
// The page index and the event's canonical fields are hashed; summaries are
// included so text repairs are covered too.
type rollingDigest struct {
	h   [32]byte
	set bool
}

func (r *rollingDigest) add(page int, ev model.Event) {
	if !r.set {
		r.h = sha256.Sum256([]byte("metaflow-events-v1"))
		r.set = true
	}
	var buf [64]byte
	binary.BigEndian.PutUint64(buf[0:], uint64(page))
	binary.BigEndian.PutUint64(buf[8:], uint64(ev.TimeNs))
	binary.BigEndian.PutUint32(buf[16:], uint32(ev.TrackID))
	binary.BigEndian.PutUint64(buf[24:], uint64(ev.SourceOffset))
	binary.BigEndian.PutUint64(buf[32:], uint64(ev.CorrectionNs))
	h := sha256.New()
	h.Write(r.h[:])
	h.Write(buf[:40])
	h.Write([]byte(ev.Summary))
	copy(r.h[:], h.Sum(nil))
}

// Chain describes the provenance of one published index.
type Chain struct {
	ManifestDigest string            `json:"manifest_sha256"`
	InputDigests   map[string]string `json:"input_sha256"`
	Pages          int               `json:"pages"`
	Events         int               `json:"events"`
	EventDigest    string            `json:"output_event_sha256"`
}

// WriteChain writes the published provenance chain next to the index.
func WriteChain(dir string, c Chain) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := filepath.Join(dir, "provenance.json.tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "provenance.json"))
}

// ChainName is the published provenance chain file.
const ChainName = "provenance.json"

// ReadChain loads the published chain.
func ReadChain(dir string) (*Chain, error) {
	data, err := os.ReadFile(filepath.Join(dir, ChainName))
	if err != nil {
		return nil, err
	}
	var c Chain
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// OutputDigest computes the deterministic SHA-256 over a committed index:
// every event in page order with its page assignment folded in. It is the
// value published as output_sha256 and must be identical across replays.
func OutputDigest(dir string) (string, error) {
	r, err := index.Open(dir)
	if err != nil {
		return "", err
	}
	defer r.Close()
	d := &rollingDigest{}
	err = r.EachPage(func(page int, evs []model.Event) error {
		for _, ev := range evs {
			d.add(page, ev)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if !d.set {
		d.h = sha256.Sum256([]byte("metaflow-events-v1"))
	}
	return hex.EncodeToString(d.h[:]), nil
}
