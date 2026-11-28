// Package ingest reads and writes the local capture container: a sequence of
// length-prefixed records, each carrying an arrival timestamp in nanoseconds,
// a CRC32C of the payload, and one RTP or RTCP datagram. It validates lengths
// and checksums, reports corruption with byte offsets, and can rebuild an
// index by rescanning the capture.
package ingest

import (
	"encoding/binary"
	"hash/crc32"

	"github.com/pion/rtp"

	"fieldpost/internal/timeline"
)

// MaxRecord is the hard per-record payload limit (8 MiB).
const MaxRecord = 8 << 20

// headerLen is length(4) + arrivalNs(8) + crc32c(4).
const headerLen = 16

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Record is one captured datagram.
type Record struct {
	Offset    int64
	ArrivalNs int64
	Payload   []byte
}

// HeaderLen exposes the encoded record header size for index accounting.
func HeaderLen() int { return headerLen }

// AppendRecord encodes one record onto buf and returns its offset within buf.
func AppendRecord(buf []byte, arrivalNs int64, payload []byte) []byte {
	off := len(buf)
	var hdr [headerLen]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(len(payload)))
	binary.LittleEndian.PutUint64(hdr[4:12], uint64(arrivalNs))
	binary.LittleEndian.PutUint32(hdr[12:16], crc32.Checksum(payload, castagnoli))
	buf = append(buf, hdr[:]...)
	buf = append(buf, payload...)
	_ = off
	return buf
}

// Scan parses the whole capture. A CRC mismatch or implausible length is
// reported with its offset and the scanner resynchronizes by searching for
// the next header whose checksum validates. A truncated tail is reported and
// the valid prefix retained. Scanning never fails fatally.
func Scan(data []byte) (recs []Record, reports []*timeline.OffsetError) {
	pos := 0
	for pos+headerLen <= len(data) {
		n := int(binary.LittleEndian.Uint32(data[pos : pos+4]))
		if n > MaxRecord {
			reports = append(reports, &timeline.OffsetError{
				Kind: timeline.ErrRecordTooLarge, Offset: int64(pos)})
			pos = resync(data, pos+1)
			continue
		}
		if pos+headerLen+n > len(data) {
			reports = append(reports, &timeline.OffsetError{
				Kind: timeline.ErrTruncated, Offset: int64(pos),
				Note: "record body cut short; valid prefix retained"})
			return recs, reports
		}
		payload := data[pos+headerLen : pos+headerLen+n]
		want := binary.LittleEndian.Uint32(data[pos+12 : pos+16])
		if crc32.Checksum(payload, castagnoli) != want {
			reports = append(reports, &timeline.OffsetError{
				Kind: timeline.ErrCRCMismatch, Offset: int64(pos)})
			pos = resync(data, pos+1)
			continue
		}
		recs = append(recs, Record{
			Offset:    int64(pos),
			ArrivalNs: int64(binary.LittleEndian.Uint64(data[pos+4 : pos+12])),
			Payload:   payload,
		})
		pos += headerLen + n
	}
	if pos != len(data) {
		reports = append(reports, &timeline.OffsetError{
			Kind: timeline.ErrTruncated, Offset: int64(pos),
			Note: "trailing bytes after last complete record"})
	}
	return recs, reports
}

// resync finds the next offset whose header CRC validates against its body.
func resync(data []byte, from int) int {
	for p := from; p+headerLen <= len(data); p++ {
		n := int(binary.LittleEndian.Uint32(data[p : p+4]))
		if n > MaxRecord || p+headerLen+n > len(data) {
			continue
		}
		want := binary.LittleEndian.Uint32(data[p+12 : p+16])
		if crc32.Checksum(data[p+headerLen:p+headerLen+n], castagnoli) == want {
			return p
		}
	}
	return len(data)
}

// IndexEntry maps one record to its capture offset.
type IndexEntry struct {
	Offset uint64
	Length uint32
}

const indexCountLen = 4
const indexEntryLen = 12

// BuildIndex encodes offsets for records produced by Scan.
func BuildIndex(recs []Record) []byte {
	out := make([]byte, indexCountLen, indexCountLen+len(recs)*indexEntryLen)
	binary.LittleEndian.PutUint32(out, uint32(len(recs)))
	for _, r := range recs {
		var e [indexEntryLen]byte
		binary.LittleEndian.PutUint64(e[0:8], uint64(r.Offset))
		binary.LittleEndian.PutUint32(e[8:12], uint32(headerLen+len(r.Payload)))
		out = append(out, e[:]...)
	}
	return out
}

// ReadIndex validates an index against the capture size. Out-of-bounds
// entries and an incomplete tail are reported with their offsets; the caller
// must then rebuild the index with Scan. A nil slice means "rebuild".
func ReadIndex(idx []byte, captureLen int64) ([]IndexEntry, []*timeline.OffsetError) {
	if len(idx) < indexCountLen {
		return nil, []*timeline.OffsetError{{Kind: timeline.ErrIndexIncomplete, Offset: 0}}
	}
	count := int(binary.LittleEndian.Uint32(idx[:4]))
	need := indexCountLen + count*indexEntryLen
	if len(idx) < need {
		return nil, []*timeline.OffsetError{{
			Kind: timeline.ErrIndexIncomplete, Offset: int64(len(idx)),
			Note: "index tail missing; rebuilding by scan"}}
	}
	entries := make([]IndexEntry, 0, count)
	for i := 0; i < count; i++ {
		base := indexCountLen + i*indexEntryLen
		e := IndexEntry{
			Offset: binary.LittleEndian.Uint64(idx[base : base+8]),
			Length: binary.LittleEndian.Uint32(idx[base+8 : base+12]),
		}
		if int64(e.Offset)+int64(e.Length) > captureLen {
			return nil, []*timeline.OffsetError{{
				Kind: timeline.ErrIndexBounds, Offset: int64(base),
				Note: "entry points past capture end; rebuilding by scan"}}
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// Kind classifies a datagram payload.
type Kind int

const (
	KindRTP Kind = iota
	KindRTCPSenderReport
	KindRTCPOther
)

// Packet is a parsed datagram with its capture arrival time.
type Packet struct {
	Kind      Kind
	ArrivalNs int64
	SSRC      uint32
	Seq       uint16
	Timestamp uint32
	Payload   []byte // RTP media payload only
	// Sender Report fields (KindRTCPSenderReport).
	NTPNs       int64
	SRTimestamp uint32
}

const ntpEpochOffset = 2208988800

// Parse classifies and parses one record payload. RTP goes through pion/rtp;
// RTCP Sender Reports are decoded directly (only the fields we anchor on).
func Parse(rec Record) (Packet, error) {
	p := Packet{ArrivalNs: rec.ArrivalNs}
	b := rec.Payload
	if len(b) >= 2 && b[1] >= 192 && b[1] <= 223 {
		if b[1] != 200 || len(b) < 28 {
			p.Kind = KindRTCPOther
			return p, nil
		}
		p.Kind = KindRTCPSenderReport
		p.SSRC = binary.BigEndian.Uint32(b[4:8])
		sec := binary.BigEndian.Uint32(b[8:12])
		frac := binary.BigEndian.Uint32(b[12:16])
		p.NTPNs = (int64(sec)-ntpEpochOffset)*1_000_000_000 +
			int64(frac)*1_000_000_000>>32
		p.SRTimestamp = binary.BigEndian.Uint32(b[16:20])
		return p, nil
	}
	var pkt rtp.Packet
	if err := pkt.Unmarshal(b); err != nil {
		return p, err
	}
	p.Kind = KindRTP
	p.SSRC = pkt.SSRC
	p.Seq = pkt.SequenceNumber
	p.Timestamp = pkt.Timestamp
	p.Payload = pkt.Payload
	return p, nil
}
