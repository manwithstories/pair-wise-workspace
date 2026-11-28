// Package store implements the write-ahead log. Each record binds a pipeline
// phase name to the staged-output offset it produced and a CRC32C checksum
// of the record body, so a crash mid-phase is detectable and the pipeline
// can roll back to the last committed boundary and rerun deterministically.
package store

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"

	"fieldpost/internal/timeline"
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Record is one WAL entry.
type Record struct {
	Phase   string
	Offset  int64  // staged byte offset the phase completed at
	Payload []byte // phase-specific data (e.g. staged file + sha256)
}

// WAL is a write-ahead log stored at a single path.
type WAL struct{ path string }

// OpenWAL returns the WAL at path (created on first append).
func OpenWAL(path string) *WAL { return &WAL{path: filepath.Clean(path)} }

// Path returns the underlying file path.
func (f *WAL) Path() string { return f.path }

// header: crc32c(4) | phaseLen(2) | phase | offset(8) | payloadLen(4) | payload
// The CRC covers everything after itself.

// Append adds one record durably (write + sync).
func (f *WAL) Append(rec Record) error {
	body := make([]byte, 0, 2+len(rec.Phase)+8+4+len(rec.Payload))
	var tmp [8]byte
	binary.LittleEndian.PutUint16(tmp[:2], uint16(len(rec.Phase)))
	body = append(body, tmp[:2]...)
	body = append(body, rec.Phase...)
	binary.LittleEndian.PutUint64(tmp[:8], uint64(rec.Offset))
	body = append(body, tmp[:8]...)
	binary.LittleEndian.PutUint32(tmp[:4], uint32(len(rec.Payload)))
	body = append(body, tmp[:4]...)
	body = append(body, rec.Payload...)

	var crc [4]byte
	binary.LittleEndian.PutUint32(crc[:], crc32.Checksum(body, castagnoli))

	fh, err := os.OpenFile(f.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer fh.Close()
	if _, err := fh.Write(append(crc[:], body...)); err != nil {
		return err
	}
	return fh.Sync()
}

// ReadAll reads and verifies every record. Any checksum failure or truncated
// record is reported as ErrCommitVerify with the byte offset; the valid
// prefix is returned alongside the error.
func (f *WAL) ReadAll() ([]Record, error) {
	data, err := os.ReadFile(f.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var recs []Record
	pos := 0
	for pos < len(data) {
		if pos+4 > len(data) {
			return recs, &timeline.OffsetError{
				Kind: timeline.ErrCommitVerify, Offset: int64(pos),
				Note: "truncated wal record header"}
		}
		want := binary.LittleEndian.Uint32(data[pos : pos+4])
		p := pos + 4
		if p+2 > len(data) {
			return recs, &timeline.OffsetError{Kind: timeline.ErrCommitVerify, Offset: int64(pos)}
		}
		pl := int(binary.LittleEndian.Uint16(data[p : p+2]))
		p += 2
		if p+pl+8+4 > len(data) {
			return recs, &timeline.OffsetError{
				Kind: timeline.ErrCommitVerify, Offset: int64(pos),
				Note: "truncated wal record body"}
		}
		phase := string(data[p : p+pl])
		p += pl
		off := int64(binary.LittleEndian.Uint64(data[p : p+8]))
		p += 8
		dl := int(binary.LittleEndian.Uint32(data[p : p+4]))
		p += 4
		if p+dl > len(data) {
			return recs, &timeline.OffsetError{
				Kind: timeline.ErrCommitVerify, Offset: int64(pos),
				Note: "truncated wal payload"}
		}
		payload := append([]byte(nil), data[p:p+dl]...)
		p += dl
		if crc32.Checksum(data[pos+4:p], castagnoli) != want {
			return recs, &timeline.OffsetError{
				Kind: timeline.ErrCommitVerify, Offset: int64(pos),
				Note: "wal checksum mismatch"}
		}
		recs = append(recs, Record{Phase: phase, Offset: off, Payload: payload})
		pos = p
	}
	return recs, nil
}

// Reset truncates the WAL after a successful commit.
func (f *WAL) Reset() error { return os.WriteFile(f.path, nil, 0o644) }

// Remove deletes the WAL file entirely.
func (f *WAL) Remove() error {
	err := os.Remove(f.path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
