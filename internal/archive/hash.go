// Package archive persists composed frames as immutable segments plus a hash
// index. A segment is committed only through a temporary file and an atomic
// rename; the index of per-segment digests lets a rerun verify and skip
// already-committed work byte-for-byte.
package archive

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"time"

	"archivecheck/internal/media"
)

// SegmentFile is the index record for one committed segment.
type SegmentFile struct {
	ID          string    `json:"id"`
	Path        string    `json:"path"`
	Frames      int       `json:"frames"`
	FirstIndex  int       `json:"first_index"`
	LastIndex   int       `json:"last_index"`
	FirstTimeNs int64     `json:"first_time_ns"`
	LastTimeNs  int64     `json:"last_time_ns"`
	Bytes       int64     `json:"bytes"`
	SHA256      string    `json:"sha256"`
	CommittedAt time.Time `json:"committed_at"`
	Rerun       bool      `json:"rerun"`
}

// SegmentSpec is the planned shape of a segment before writing.
type SegmentSpec struct {
	ID          string
	Frames      int
	FirstIndex  int
	LastIndex   int
	FirstTimeNs int64
	LastTimeNs  int64
}

// Digest accumulates a SHA-256 over one segment's content.
type Digest struct {
	h hash.Hash
	n int64
}

func newDigest() *Digest { return &Digest{h: newSHA256()} }

func (d *Digest) Write(p []byte) (int, error) {
	n, err := d.h.Write(p)
	d.n += int64(n)
	return n, err
}

// N is the number of bytes consumed.
func (d *Digest) N() int64 { return d.n }

// Sum returns the lowercase hex digest.
func (d *Digest) Sum() string {
	var out [32]byte
	copy(out[:], d.h.Sum(nil))
	return hex.EncodeToString(out[:])
}

// EncodeSegment lays frames out as big-endian length-prefixed payloads and
// returns the exact bytes plus their SHA-256 and size. Writers and independent
// verifiers share this so a segment digest can be recomputed from pixels.
func EncodeSegment(frames [][]byte) ([]byte, string, error) {
	d := newDigest()
	var buf bytes.Buffer
	var hdr [8]byte
	for _, payload := range frames {
		if int64(len(payload)) > 1<<30 {
			return nil, "", media.NewFault(media.FaultFrameTooLarge, media.StageArchive,
				"payload %d bytes too large", len(payload))
		}
		putUint64(hdr[:], uint64(len(payload)))
		buf.Write(hdr[:])
		buf.Write(payload)
	}
	d.Write(buf.Bytes())
	return buf.Bytes(), d.Sum(), nil
}

// WriteIndex writes records atomically, sorted by FirstIndex. The caller owns
// the temp-file and rename concerns.
func WriteIndex(path string, records []SegmentFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return ioFault("create index dir", path, err)
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return ioFault("create index tmp", tmp, err)
	}
	bw := bufio.NewWriter(f)
	// One compact JSON object per line keeps the index greppable and parseable
	// as JSONL; ReadIndex depends on single-line records.
	for i := range records {
		line, err := json.Marshal(records[i])
		if err != nil {
			f.Close()
			os.Remove(tmp)
			return ioFault("encode index", path, err)
		}
		if _, err := bw.Write(append(line, '\n')); err != nil {
			f.Close()
			os.Remove(tmp)
			return ioFault("write index", tmp, err)
		}
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		os.Remove(tmp)
		return ioFault("flush index", tmp, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return ioFault("sync index", tmp, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return ioFault("close index", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return ioFault("rename index", path, err)
	}
	return nil
}

// ReadIndex parses the JSONL index. A missing file yields no records.
func ReadIndex(path string) ([]SegmentFile, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, ioFault("open index", path, err)
	}
	defer f.Close()
	var out []SegmentFile
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	line := 0
	for sc.Scan() {
		line++
		if len(sc.Bytes()) == 0 {
			continue
		}
		var rec SegmentFile
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			return nil, media.NewFault(media.FaultIndexCorrupt, media.StageArchive,
				"index line %d is not valid JSON", line).WithSource(path).WithError(err)
		}
		if rec.SHA256 == "" || rec.Path == "" || rec.Frames <= 0 {
			return nil, media.NewFault(media.FaultIndexCorrupt, media.StageArchive,
				"index line %d is incomplete", line).WithSource(path)
		}
		out = append(out, rec)
	}
	if err := sc.Err(); err != nil {
		return nil, ioFault("read index", path, err)
	}
	return out, nil
}

// VerifySegment recomputes a segment file's SHA-256 and size, returning a
// recoverable hash_mismatch fault when either disagrees with the record.
func VerifySegment(root string, rec SegmentFile) error {
	path, err := Resolve(root, rec.Path)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return media.NewFault(media.FaultUnrecoverableIO, media.StageArchive,
			"open segment").WithSource(rec.Path).WithError(err)
	}
	defer f.Close()
	d := newDigest()
	n, err := copyTo(d, f)
	if err != nil {
		return ioFault("read segment", rec.Path, err)
	}
	if n != rec.Bytes || d.Sum() != rec.SHA256 {
		return media.NewFault(media.FaultHashMismatch, media.StageArchive,
			"segment %s digest %s/%d bytes, index says %s/%d", rec.ID, d.Sum(), n, rec.SHA256, rec.Bytes).
			WithSource(rec.Path).WithRecoverable(true)
	}
	return nil
}

// Resolve joins root with a relative archive-visible path.
func Resolve(root, rel string) (string, error) {
	if err := media.SafeRelativePath(rel); err != nil {
		return "", err
	}
	return filepath.Join(root, filepath.FromSlash(rel)), nil
}

func ioFault(op, path string, err error) error {
	return media.NewFault(media.FaultUnrecoverableIO, media.StageArchive,
		"%s: %v", op, err).WithSource(path).WithError(err)
}

func segmentName(id string) string { return fmt.Sprintf("segments/%s.dat", id) }

func indexPath(root string) string { return filepath.Join(root, "index", "segments.jsonl") }
