package parse

import (
	"encoding/binary"
	"fmt"
	"io"

	"metaflow/internal/model"
)

// SEI payload type understood by the kernel: user_data_unregistered.
const (
	seiPayloadUserData = 5
	seiUUIDLen         = 16
	seiTimeLen         = 4
	seiPayloadLen      = seiUUIDLen + seiTimeLen
	// maxSEINal bounds the bytes buffered to unescape one SEI NAL.
	maxSEINal = 2 << 20
)

// parseSEI scans an Annex-B byte stream for SEI NAL units. Each
// user_data_unregistered message becomes a record whose offset is the start
// code of the NAL. Payloads are unescaped (00 00 03 -> 00 00) with a logical
// to physical offset map, so a bad length is still reported at the exact byte
// that encoded it.
func parseSEI(s *source, r io.ReaderAt, emit Emitter) error {
	var seq int64
	pos := int64(0)
	for {
		scStart, scLen, ok, err := findStartCode(r, pos, s.size)
		if err != nil {
			return errAt(s.trackID, model.CodeInputIO, pos, "scan start code", err)
		}
		if !ok {
			return nil
		}
		hdrOff := scStart + int64(scLen)
		if hdrOff >= s.size {
			return failOffset(s, model.CodeTruncatedHeader, hdrOff, "NAL header truncated")
		}
		hdr, err := readAtExact(s, r, hdrOff, 1, model.CodeTruncatedHeader, "NAL header")
		if err != nil {
			return err
		}
		next, nextLen, found, err := findStartCode(r, hdrOff+1, s.size)
		if err != nil {
			return errAt(s.trackID, model.CodeInputIO, hdrOff, "scan NAL end", err)
		}
		nalEnd := s.size
		if found {
			nalEnd = next
		}
		if hdr[0]&0x1f == 6 { // SEI NAL
			if err := parseSEINal(s, r, scStart, hdrOff+1, nalEnd, &seq, emit); err != nil {
				return err
			}
		}
		if !found {
			return nil
		}
		pos = next + int64(nextLen)
	}
}

// unescape reads the physical NAL payload, removes emulation-prevention
// bytes, and records the physical offset of every logical byte.
func unescape(s *source, r io.ReaderAt, start, end int64) ([]byte, []int64, error) {
	if end < start {
		return nil, nil, failOffset(s, model.CodeOffsetOutOfBounds, start, "NAL end precedes start")
	}
	span := end - start
	if span > maxSEINal {
		return nil, nil, failOffset(s, model.CodeRecordTooLarge, start, "SEI NAL exceeds record ceiling")
	}
	raw, err := readAtExact(s, r, start, span, model.CodeOffsetOutOfBounds, "NAL payload")
	if err != nil {
		return nil, nil, err
	}
	buf := make([]byte, 0, len(raw))
	phys := make([]int64, 0, len(raw))
	zeros := 0
	for i, b := range raw {
		if zeros >= 2 && b == 0x03 {
			zeros = 0 // emulation-prevention byte, not payload
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		buf = append(buf, b)
		phys = append(phys, start+int64(i))
	}
	return buf, phys, nil
}

// parseSEINal walks the SEI payloads of one NAL unit.
func parseSEINal(s *source, r io.ReaderAt, nalStart, bodyStart, nalEnd int64, seq *int64, emit Emitter) error {
	buf, phys, err := unescape(s, r, bodyStart, nalEnd)
	if err != nil {
		return err
	}
	p := 0
	for p < len(buf) {
		// rbsp trailing bits plus Annex-B trailing_zero_8bits end the NAL.
		if allZero(buf[p+1:]) && (buf[p] == 0x80 || buf[p] == 0) {
			return nil
		}
		payloadType, tn, err := readSEIInt(buf, p)
		if err != nil {
			return failOffset(s, model.CodeTruncatedHeader, phys[p], "SEI payload type truncated")
		}
		typeStart := p
		p += tn
		if p >= len(buf) {
			return failOffset(s, model.CodeTruncatedHeader, phys[typeStart], "SEI payload size truncated")
		}
		sizeStart := p
		payloadSize, sn, err := readSEIInt(buf, p)
		if err != nil {
			return failOffset(s, model.CodeTruncatedHeader, phys[sizeStart], "SEI payload size truncated")
		}
		sizePhys := phys[sizeStart]
		p += sn
		if payloadSize > MaxRecordBytes {
			return failOffset(s, model.CodeRecordTooLarge, sizePhys,
				fmt.Sprintf("SEI payload type %d exceeds record ceiling", payloadType))
		}
		if payloadSize > uint64(len(buf)-p) {
			return failOffset(s, model.CodeInvalidLength, sizePhys,
				fmt.Sprintf("SEI payload type %d length %d overruns NAL by %d bytes",
					payloadType, payloadSize, payloadSize-uint64(len(buf)-p)))
		}
		dataStart := p
		p += int(payloadSize)
		if payloadType == seiPayloadUserData {
			rec, err := seiRecord(s, nalStart, buf, phys, dataStart, p, seq)
			if err != nil {
				return err
			}
			if err := emit(rec); err != nil {
				return err
			}
		}
	}
	return nil
}

func seiRecord(s *source, nalStart int64, buf []byte, phys []int64, dataStart, dataEnd int, seq *int64) (model.Record, error) {
	if dataEnd-dataStart < seiPayloadLen {
		return model.Record{}, failOffset(s, model.CodeMalformedRecord, phys[dataStart],
			"user_data_unregistered payload too short")
	}
	ms := int64(binary.BigEndian.Uint32(buf[dataStart+seiUUIDLen : dataStart+seiPayloadLen]))
	*seq++
	return model.Record{
		TrackID:      s.trackID,
		Kind:         model.KindSEI,
		Seq:          *seq,
		SourceOffset: nalStart,
		SourceEnd:    phys[dataEnd-1] + 1,
		SourceNs:     ms * 1_000_000,
		Summary:      "sei user_data_unregistered",
	}, nil
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// readSEIInt decodes the ff-extended integer form used by SEI headers.
func readSEIInt(buf []byte, off int) (uint64, int, error) {
	var v uint64
	for i := 0; ; i++ {
		if off+i >= len(buf) {
			return 0, 0, io.ErrUnexpectedEOF
		}
		b := buf[off+i]
		v += uint64(b)
		if b != 0xff {
			return v, i + 1, nil
		}
		if i > 8 {
			return 0, 0, io.ErrUnexpectedEOF
		}
	}
}

// findStartCode locates the next 00 00 01 prefix at or after from. It returns
// the offset of the first zero and the prefix length (3 or 4).
func findStartCode(r io.ReaderAt, from, size int64) (int64, int, bool, error) {
	const chunk = 64 * 1024
	buf := make([]byte, chunk+3)
	for pos := from; pos < size; {
		n := int64(chunk)
		if rem := size - pos; rem < n {
			n = rem
		}
		if _, err := r.ReadAt(buf[:n], pos); err != nil && err != io.EOF {
			return 0, 0, false, err
		}
		window := buf[:n]
		for i := 0; i+2 < len(window); i++ {
			if window[i] == 0 && window[i+1] == 0 && window[i+2] == 1 {
				off := pos + int64(i)
				if i > 0 && window[i-1] == 0 {
					return off - 1, 4, true, nil
				}
				return off, 3, true, nil
			}
		}
		if n < chunk {
			return 0, 0, false, nil
		}
		// Keep two bytes of overlap so a prefix split across chunks is seen.
		pos += n - 2
	}
	return 0, 0, false, nil
}
