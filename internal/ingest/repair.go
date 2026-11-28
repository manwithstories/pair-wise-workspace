package ingest

import (
	"encoding/binary"
	"io"
	"os"

	"bcast/internal/fault"
)

// RepairMagic identifies a local repair record file.
const RepairMagic = "BCRR"

// FileRepairStore is a RepairStore backed by the local repair record
// written alongside a trace. Records are bounded by the fixture that wrote
// them; the whole map is loaded once and held in memory.
type FileRepairStore struct {
	payloads map[uint16][]byte
}

// OpenRepairStore loads a repair record. A missing file yields an empty
// store, not an error: losses then simply cannot be repaired.
func OpenRepairStore(path string) (*FileRepairStore, error) {
	s := &FileRepairStore{payloads: make(map[uint16][]byte)}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, fault.Wrap(fault.KindIO, "ingest", err, "open repair record")
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil || string(magic[:]) != RepairMagic {
		return nil, fault.New(fault.KindCorrupt, "ingest", -1, -1, "bad repair record magic")
	}
	var hdr [4]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return nil, fault.Wrap(fault.KindTruncated, "ingest", err, "repair record header")
	}
	for i, n := 0, int(binary.BigEndian.Uint32(hdr[:])); i < n; i++ {
		var eh [4]byte
		if _, err := io.ReadFull(f, eh[:]); err != nil {
			return nil, fault.Wrap(fault.KindTruncated, "ingest", err, "repair entry header")
		}
		seq, ln := binary.BigEndian.Uint16(eh[0:2]), binary.BigEndian.Uint16(eh[2:4])
		payload := make([]byte, ln)
		if _, err := io.ReadFull(f, payload); err != nil {
			return nil, fault.Wrap(fault.KindTruncated, "ingest", err, "repair entry payload")
		}
		s.payloads[seq] = payload
	}
	return s, nil
}

// Lookup returns the repaired payload for a lost sequence number.
func (s *FileRepairStore) Lookup(seq uint16) ([]byte, bool) {
	p, ok := s.payloads[seq]
	return p, ok
}

// Len reports how many repair entries are available.
func (s *FileRepairStore) Len() int { return len(s.payloads) }
