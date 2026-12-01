// Package txn implements the write-ahead journal, atomic commit and
// rollback that make pipeline runs recoverable. Each stage first records a
// begin record, performs its work, then records a committed record carrying
// the output boundary and checksum. On restart the journal is replayed:
// committed stages are skipped and only uncommitted work is redone, so no
// validated output is ever appended twice.
package txn

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Stage names recorded in the journal, in pipeline order.
const (
	StageProbe = "probe"
	StageEdit  = "edit"
	StageAudio = "audio"
	StageFinal = "final"
)

// Stages is the ordered pipeline.
var Stages = []string{StageProbe, StageEdit, StageAudio, StageFinal}

// Record is one journal frame.
type Record struct {
	Magic    string `json:"magic"`
	Seq      int64  `json:"seq"`
	Stage    string `json:"stage"`
	State    string `json:"state"` // begin | committed
	Output   string `json:"output,omitempty"`
	Bytes    int64  `json:"bytes,omitempty"`
	Samples  int64  `json:"samples,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Payload  string `json:"payload,omitempty"` // stage-specific JSON
	FrameSum string `json:"frame_sum"`         // sha256 of all preceding fields
}

const (
	journalName = "journal.wal"
	journalMagic = "MEDIAD-WAL1"
	framePrefix  = 0x57 // 'W'
)

// Journal is an append-only write-ahead log with read-back validation.
type Journal struct {
	path    string
	f       *os.File
	seq     int64
	records []Record
}

// OpenJournal opens or creates the journal inside workDir and replays it.
// A checksum failure aborts with KindJournalChecksum so the runner can
// roll back rather than trust corrupt state.
func OpenJournal(workDir string) (*Journal, error) {
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, err
	}
	j := &Journal{path: filepath.Join(workDir, journalName)}
	if err := j.replay(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	j.f = f
	return j, nil
}

func (j *Journal) replay() error {
	f, err := os.Open(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	br := newFrameReader(f)
	for {
		rec, err := br.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return journalError(err.Error())
		}
		if rec.Magic != journalMagic || rec.FrameSum != rec.computeSum() {
			return journalError("journal frame checksum mismatch at seq " +
				fmt.Sprint(rec.Seq))
		}
		j.records = append(j.records, *rec)
		if rec.Seq > j.seq {
			j.seq = rec.Seq
		}
	}
	return nil
}

// Begin records the start of a stage. A begin without a matching committed
// record marks the stage as the recovery point.
func (j *Journal) Begin(stage, payload string) error {
	j.seq++
	return j.write(Record{
		Magic: journalMagic, Seq: j.seq, Stage: stage,
		State: "begin", Payload: payload,
	})
}

// Commit records a validated stage output with its boundary and hash.
func (j *Journal) Commit(stage, output string, bytes, samples int64, sum string, payload string) error {
	j.seq++
	return j.write(Record{
		Magic: journalMagic, Seq: j.seq, Stage: stage, State: "committed",
		Output: output, Bytes: bytes, Samples: samples,
		SHA256: sum, Payload: payload,
	})
}

func (j *Journal) write(r Record) error {
	return j.writeFrame(r)
}

func (j *Journal) writeFrame(r Record) error {
	r.FrameSum = r.computeSum()
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var hdr [5]byte
	hdr[0] = framePrefix
	for i := 0; i < 4; i++ {
		hdr[1+i] = byte(len(b) >> (8 * (3 - i)))
	}
	if _, err := j.f.Write(hdr[:]); err != nil {
		return diskError(err.Error())
	}
	if _, err := j.f.Write(b); err != nil {
		return diskError(err.Error())
	}
	if err := j.f.Sync(); err != nil {
		return diskError(err.Error())
	}
	j.records = append(j.records, r)
	return nil
}

func (r Record) computeSum() string {
	core := fmt.Sprintf("%s|%d|%s|%s|%s|%d|%d|%s|%s",
		r.Magic, r.Seq, r.Stage, r.State, r.Output, r.Bytes, r.Samples,
		r.SHA256, r.Payload)
	sum := sha256.Sum256([]byte(core))
	return hex.EncodeToString(sum[:])
}

// Close flushes and closes the journal.
func (j *Journal) Close() error {
	if j.f != nil {
		return j.f.Close()
	}
	return nil
}

// IsCommitted reports whether a stage has a validated commit record.
func (j *Journal) IsCommitted(stage string) bool {
	for _, r := range j.records {
		if r.Stage == stage && r.State == "committed" {
			return true
		}
	}
	return false
}

// HasHistory reports whether the journal already contained records when it
// was opened, i.e. the current process is recovering earlier work.
func (j *Journal) HasHistory() bool { return len(j.records) > 0 }

// Committed returns the commit record for a stage, or nil.
func (j *Journal) Committed(stage string) *Record {
	for i := range j.records {
		if j.records[i].Stage == stage && j.records[i].State == "committed" {
			return &j.records[i]
		}
	}
	return nil
}

// FirstUncommitted returns the earliest stage lacking a commit, or "".
func (j *Journal) FirstUncommitted() string {
	for _, s := range Stages {
		if !j.IsCommitted(s) {
			return s
		}
	}
	return ""
}

// frameReader decodes length-prefixed JSON frames.
type frameReader struct{ r io.Reader }

func newFrameReader(r io.Reader) *frameReader { return &frameReader{r: r} }

func (fr *frameReader) next() (*Record, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(fr.r, hdr[:]); err != nil {
		return nil, err
	}
	if hdr[0] != framePrefix {
		return nil, errors.New("bad frame prefix")
	}
	n := int(hdr[1])<<24 | int(hdr[2])<<16 | int(hdr[3])<<8 | int(hdr[4])
	if n <= 0 || n > 16<<20 {
		return nil, errors.New("implausible frame length")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(fr.r, b); err != nil {
		return nil, err
	}
	var rec Record
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}
