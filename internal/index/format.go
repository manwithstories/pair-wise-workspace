// Package index builds and queries the random-access index over a repaired
// timeline. The index file carries the source fingerprint and a format
// version; both are verified on load.
package index

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"

	"mediarc/internal/media"
)

// Magic identifies the index file format.
const Magic = "MRIDX001"

// Version is the index format version; mismatches are rejected on load.
const Version uint32 = 1

// ErrVersionMismatch is returned when loading an index of another version.
var ErrVersionMismatch = errors.New("index version mismatch")

// ErrFingerprintMismatch is returned when the index was built for another
// source file.
var ErrFingerprintMismatch = errors.New("index fingerprint mismatch")

// Marshal serializes the index deterministically: fixed field order,
// big-endian integers, records pre-sorted by Build.
func (ix *Index) Marshal() []byte {
	var w writer
	w.bytes([]byte(Magic))
	w.u32(ix.Version)
	w.bytes(ix.Fingerprint[:])
	w.u32(uint32(len(ix.Gaps)))
	for _, g := range ix.Gaps {
		w.str(g.ID)
		w.u32(uint32(g.Code))
		w.u32(g.TrackID)
		w.i32(int32(g.Fragment))
		w.i64(g.Offset)
		w.i64(g.Length)
		w.u8(uint8(g.State))
		w.str(g.Detail)
	}
	w.u32(uint32(len(ix.Keyframes)))
	for _, k := range ix.Keyframes {
		w.i64(int64(k.Tick))
		w.sampleRef(k.Sample)
	}
	w.u32(uint32(len(ix.Events)))
	for _, e := range ix.Events {
		w.str(e.ID)
		w.u8(uint8(e.Kind))
		w.u32(e.TrackID)
		w.i64(int64(e.Tick))
		w.i64(int64(e.Duration))
		w.u8(boolByte(e.Located))
		w.str(e.Label)
		w.sampleRef(e.Sample)
	}
	return w.buf.Bytes()
}

// Digest is the content hash of the serialized index. Identical inputs and
// seed produce identical digests across runs.
func (ix *Index) Digest() [32]byte { return sha256.Sum256(ix.Marshal()) }

// WriteFile writes the index file.
func (ix *Index) WriteFile(path string) error {
	return os.WriteFile(path, ix.Marshal(), 0o644)
}

// ReadFile loads an index, verifying magic, version and source fingerprint.
func ReadFile(path string, fingerprint [32]byte) (*Index, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	ix, err := Unmarshal(data)
	if err != nil {
		return nil, err
	}
	if ix.Fingerprint != fingerprint {
		return nil, ErrFingerprintMismatch
	}
	return ix, nil
}

// Unmarshal parses an index file, rejecting truncation and bad versions.
func Unmarshal(data []byte) (*Index, error) {
	r := &reader{data: data}
	magic, err := r.take(len(Magic))
	if err != nil || string(magic) != Magic {
		return nil, errors.New("bad index magic")
	}
	ix := &Index{}
	if ix.Version, err = r.u32(); err != nil {
		return nil, err
	}
	if ix.Version != Version {
		return nil, fmt.Errorf("%w: got %d want %d", ErrVersionMismatch, ix.Version, Version)
	}
	fp, err := r.take(32)
	if err != nil {
		return nil, err
	}
	copy(ix.Fingerprint[:], fp)
	ngap, err := r.u32()
	if err != nil {
		return nil, err
	}
	for i := uint32(0); i < ngap; i++ {
		var g media.Gap
		if g.ID, err = r.str(); err != nil {
			return nil, err
		}
		var code, track uint32
		var frag int32
		var b uint8
		if code, err = r.u32(); err != nil {
			return nil, err
		}
		if track, err = r.u32(); err != nil {
			return nil, err
		}
		if frag, err = r.i32(); err != nil {
			return nil, err
		}
		if g.Offset, err = r.i64(); err != nil {
			return nil, err
		}
		if g.Length, err = r.i64(); err != nil {
			return nil, err
		}
		if b, err = r.u8(); err != nil {
			return nil, err
		}
		if g.Detail, err = r.str(); err != nil {
			return nil, err
		}
		g.Code = media.FaultCode(code)
		g.TrackID = track
		g.Fragment = int(frag)
		g.State = media.GapState(b)
		ix.Gaps = append(ix.Gaps, g)
	}
	nkf, err := r.u32()
	if err != nil {
		return nil, err
	}
	for i := uint32(0); i < nkf; i++ {
		var k media.Keyframe
		var tick int64
		if tick, err = r.i64(); err != nil {
			return nil, err
		}
		k.Tick = media.Ticks(tick)
		if k.Sample, err = r.sampleRef(); err != nil {
			return nil, err
		}
		ix.Keyframes = append(ix.Keyframes, k)
	}
	nev, err := r.u32()
	if err != nil {
		return nil, err
	}
	for i := uint32(0); i < nev; i++ {
		var e media.Event
		if e.ID, err = r.str(); err != nil {
			return nil, err
		}
		var kind, located uint8
		var tick, dur int64
		if kind, err = r.u8(); err != nil {
			return nil, err
		}
		if e.TrackID, err = r.u32(); err != nil {
			return nil, err
		}
		if tick, err = r.i64(); err != nil {
			return nil, err
		}
		if dur, err = r.i64(); err != nil {
			return nil, err
		}
		if located, err = r.u8(); err != nil {
			return nil, err
		}
		if e.Label, err = r.str(); err != nil {
			return nil, err
		}
		if e.Sample, err = r.sampleRef(); err != nil {
			return nil, err
		}
		e.Kind = media.EventKind(kind)
		e.Tick = media.Ticks(tick)
		e.Duration = media.Ticks(dur)
		e.Located = located != 0
		ix.Events = append(ix.Events, e)
	}
	if r.pos != len(r.data) {
		return nil, errors.New("trailing bytes after index")
	}
	return ix, nil
}

func boolByte(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}

type writer struct{ buf bytes.Buffer }

func (w *writer) bytes(b []byte) { w.buf.Write(b) }
func (w *writer) u8(v uint8)     { w.buf.WriteByte(v) }
func (w *writer) u16(v uint16) {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	w.buf.Write(b[:])
}
func (w *writer) u32(v uint32) {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	w.buf.Write(b[:])
}
func (w *writer) i32(v int32) { w.u32(uint32(v)) }
func (w *writer) i64(v int64) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(v))
	w.buf.Write(b[:])
}
func (w *writer) str(s string) {
	w.u16(uint16(len(s)))
	w.buf.WriteString(s)
}
func (w *writer) sampleRef(s media.SampleRef) {
	w.u32(s.TrackID)
	w.i32(int32(s.Fragment))
	w.i32(int32(s.Index))
	w.i64(s.Offset)
	w.i64(s.Size)
	w.bytes(s.SHA256[:])
}

type reader struct {
	data []byte
	pos  int
}

var errTruncated = errors.New("truncated index file")

func (r *reader) take(n int) ([]byte, error) {
	if n < 0 || r.pos+n > len(r.data) {
		return nil, errTruncated
	}
	b := r.data[r.pos : r.pos+n]
	r.pos += n
	return b, nil
}
func (r *reader) u8() (uint8, error) {
	b, err := r.take(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}
func (r *reader) u16() (uint16, error) {
	b, err := r.take(2)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint16(b), nil
}
func (r *reader) u32() (uint32, error) {
	b, err := r.take(4)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(b), nil
}
func (r *reader) i32() (int32, error) {
	v, err := r.u32()
	return int32(v), err
}
func (r *reader) i64() (int64, error) {
	b, err := r.take(8)
	if err != nil {
		return 0, err
	}
	return int64(binary.BigEndian.Uint64(b)), nil
}
func (r *reader) str() (string, error) {
	n, err := r.u16()
	if err != nil {
		return "", err
	}
	b, err := r.take(int(n))
	return string(b), err
}
func (r *reader) sampleRef() (media.SampleRef, error) {
	var s media.SampleRef
	var err error
	var frag, idx int32
	if s.TrackID, err = r.u32(); err != nil {
		return s, err
	}
	if frag, err = r.i32(); err != nil {
		return s, err
	}
	if idx, err = r.i32(); err != nil {
		return s, err
	}
	if s.Offset, err = r.i64(); err != nil {
		return s, err
	}
	if s.Size, err = r.i64(); err != nil {
		return s, err
	}
	sum, err := r.take(32)
	if err != nil {
		return s, err
	}
	copy(s.SHA256[:], sum)
	s.Fragment = int(frag)
	s.Index = int(idx)
	return s, nil
}
