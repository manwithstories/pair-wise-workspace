package mpx

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
)

// ScanFault describes a structural defect found while scanning.
type ScanFault struct {
	Kind        string
	Offset      int64
	PacketOrd   int64
	LastGoodPts int64
	Stream      int
	Message     string
}

// ScanResult aggregates a full packet scan.
type ScanResult struct {
	Packets     []Packet
	Faults      []ScanFault
	LastGood    map[uint8]Packet
	Truncated   bool
	FileSize    int64
	faultOffset map[int64]bool // packet offsets already reported as damaged
}

type badMagicError struct{ offset int64 }

func (e *badMagicError) Error() string { return "mpx: packet magic mismatch" }

type crcError struct{ offset int64 }

func (e *crcError) Error() string { return "mpx: packet crc mismatch" }

// ScanFile streams every packet of path. It never loads more than one
// packet payload into memory at a time.
func ScanFile(path string, h *Header) (*ScanResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	tr := &trackedReader{f: f, pos: h.HeaderBytes}
	if err := tr.seekAbs(h.HeaderBytes); err != nil {
		return nil, err
	}
	res := &ScanResult{FileSize: fi.Size(), LastGood: map[uint8]Packet{},
		faultOffset: map[int64]bool{}}
	indexByOffset := map[uint64]int{}
	for i, e := range h.Index {
		indexByOffset[e.Offset] = i
	}
	var ordinal int64
	for tr.pos < fi.Size() {
		off := tr.pos
		pkt, perr := readOnePacket(tr, ordinal)
		if perr != nil {
			if handleReadError(perr, off, ordinal, res, tr, fi, h) {
				break
			}
			ordinal++
			continue
		}
		classifyAgainstIndex(pkt, off, ordinal, res, indexByOffset, h)
		res.Packets = append(res.Packets, *pkt)
		res.LastGood[pkt.Stream] = *pkt
		ordinal++
	}
	detectIndexGaps(h, res)
	return res, nil
}

// classifyAgainstIndex marks a packet index-known or reports an index gap.
// Packet trailer CRC already passed, so an index mismatch means the index
// record is unreliable; the packet itself is kept for downstream stages.
func classifyAgainstIndex(pkt *Packet, off, ordinal int64, res *ScanResult,
	indexByOffset map[uint64]int, h *Header) {
	if idx, ok := indexByOffset[uint64(off)]; ok {
		e := h.Index[idx]
		if e.CRC != pkt.CRC || e.Pts != pkt.Pts || e.Size != uint32(len(pkt.Payload)) {
			pkt.IndexKnown = false
			pkt.IndexOrdinal = -1
			res.faultOffset[off] = true
			res.Faults = append(res.Faults, ScanFault{
				Kind: "index_gap", Offset: off, PacketOrd: ordinal,
				LastGoodPts: lastGoodPts(res, pkt.Stream), Stream: int(pkt.Stream),
				Message: "index record checksum does not match on-disk packet",
			})
			return
		}
		pkt.IndexKnown = true
		pkt.IndexOrdinal = idx
		return
	}
	pkt.IndexKnown = false
	pkt.IndexOrdinal = -1
	res.faultOffset[off] = true
	res.Faults = append(res.Faults, ScanFault{
		Kind: "index_gap", Offset: off, PacketOrd: ordinal,
		LastGoodPts: lastGoodPts(res, pkt.Stream), Stream: int(pkt.Stream),
		Message: "packet present on disk but missing from index",
	})
}

func lastGoodPts(res *ScanResult, stream uint8) int64 {
	if p, ok := res.LastGood[stream]; ok {
		return int64(p.Pts)
	}
	return -1
}

// handleReadError returns true when scanning must stop.
func handleReadError(perr error, off, ordinal int64, res *ScanResult,
	tr *trackedReader, fi os.FileInfo, h *Header) bool {
	if errors.Is(perr, io.EOF) || errors.Is(perr, io.ErrUnexpectedEOF) {
		res.Truncated = true
		res.faultOffset[off] = true
		res.Faults = append(res.Faults, ScanFault{
			Kind: "truncated_packet", Offset: off, PacketOrd: ordinal,
			Message: "packet header or payload runs past end of file",
		})
		return true
	}
	var bad *badMagicError
	if errors.As(perr, &bad) || isCRC(perr) {
		res.faultOffset[off] = true
		res.Faults = append(res.Faults, ScanFault{
			Kind: "corrupt_packet", Offset: off, PacketOrd: ordinal,
			Message: perr.Error(),
		})
		next := nextIndexOffset(h, off)
		if next < 0 || next >= fi.Size() {
			res.Truncated = true
			return true
		}
		if err := tr.seekAbs(next); err != nil {
			res.Truncated = true
			return true
		}
		return false
	}
	res.Faults = append(res.Faults, ScanFault{
		Kind: "corrupt_packet", Offset: off, PacketOrd: ordinal,
		Message: perr.Error(),
	})
	return true
}

func isCRC(err error) bool {
	var e *crcError
	return errors.As(err, &e)
}

func nextIndexOffset(h *Header, off int64) int64 {
	for _, e := range h.Index {
		if int64(e.Offset) > off {
			return int64(e.Offset)
		}
	}
	return -1
}

func readOnePacket(tr *trackedReader, ordinal int64) (*Packet, error) {
	var head [20]byte
	if _, err := io.ReadFull(tr, head[:]); err != nil {
		return nil, err
	}
	off := tr.pos - 20
	if binary.BigEndian.Uint32(head[0:4]) != PacketMagic {
		return nil, &badMagicError{offset: off}
	}
	p := &Packet{Offset: off, Ordinal: ordinal, HeaderSize: 20}
	p.Stream = head[4]
	p.Flags = head[5]
	p.Pts = binary.BigEndian.Uint64(head[8:16])
	size := binary.BigEndian.Uint32(head[16:20])
	p.Payload = make([]byte, size)
	if _, err := io.ReadFull(tr, p.Payload); err != nil {
		return nil, err
	}
	crc, err := ReadU32(tr)
	if err != nil {
		return nil, err
	}
	p.CRC = crc
	if want := CRC32(append(head[:], p.Payload...)); want != crc {
		return p, &crcError{offset: off}
	}
	return p, nil
}

func detectIndexGaps(h *Header, res *ScanResult) {
	seen := map[int]bool{}
	for _, p := range res.Packets {
		if p.IndexKnown {
			seen[p.IndexOrdinal] = true
		}
	}
	for i, e := range h.Index {
		if seen[i] {
			continue
		}
		// A corrupt or truncated packet never enters res.Packets, so its
		// index entry is expected to be unmatched; do not double-report it.
		if res.faultOffset[int64(e.Offset)] {
			continue
		}
		res.Faults = append(res.Faults, ScanFault{
			Kind: "index_gap", Offset: int64(e.Offset),
			PacketOrd: -1, Stream: int(e.Stream),
			Message: "index entry has no matching packet on disk",
		})
	}
}
