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
)

// parseSEI scans an Annex-B byte stream for SEI NAL units. Each
// user_data_unregistered message becomes a record whose offset is the start
// code of the NAL. Length fields are validated against the NAL boundary and a
// bad length is reported at the exact byte that encoded it.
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
		// A four-byte start code consumes a leading zero that belongs to
		// the next NAL's prefix; trim trailing zeros from this NAL.
		for nalEnd > hdrOff+1 && mustByte(r, nalEnd-1) == 0 {
			nalEnd--
		}
		nalType := hdr[0] & 0x1f
		if nalType == 6 {
			if err := parseSEINal(s, r, scStart, nalEnd, hdrOff+1, &seq, emit); err != nil {
				return err
			}
		}
		if !found {
			return nil
		}
		pos = next + int64(nextLen)
	}
}

// parseSEINal walks the SEI payloads between bodyStart and nalEnd.
func parseSEINal(s *source, r io.ReaderAt, nalStart, nalEnd, bodyStart int64, seq *int64, emit Emitter) error {
	p := bodyStart
	for p < nalEnd {
		// rbsp trailing bits: a lone 0x80 terminates the payload list.
		t, err := readByteAt(r, p)
		if err != nil {
			return failOffset(s, model.CodeTruncatedHeader, p, "SEI payload type truncated")
		}
		if t == 0x80 && nalEnd-p == 1 {
			return nil
		}
		payloadType, n, err := readSEIInt(r, p, nalEnd)
		if err != nil {
			return failOffset(s, model.CodeTruncatedHeader, p, "SEI payload type truncated")
		}
		typeEnd := p + int64(n)
		sizeOff := typeEnd
		payloadSize, n2, err := readSEIInt(r, sizeOff, nalEnd)
		if err != nil {
			return failOffset(s, model.CodeTruncatedHeader, sizeOff, "SEI payload size truncated")
		}
		dataStart := sizeOff + int64(n2)
		dataEnd := dataStart + int64(payloadSize)
		if payloadSize > MaxRecordBytes {
			return failOffset(s, model.CodeRecordTooLarge, sizeOff,
				fmt.Sprintf("SEI payload type %d exceeds record ceiling", payloadType))
		}
		if dataEnd > nalEnd || dataEnd < dataStart {
			// The declared length overruns the NAL it lives in. Report the
			// offset of the size field itself so damage maps to the byte.
			return failOffset(s, model.CodeInvalidLength, sizeOff,
				fmt.Sprintf("SEI payload type %d length %d overruns NAL by %d bytes",
					payloadType, payloadSize, dataEnd-nalEnd))
		}
		if payloadType == seiPayloadUserData {
			rec, err := seiRecord(s, r, nalStart, dataStart, dataEnd, int64(payloadSize), seq)
			if err != nil {
				return err
			}
			if err := emit(rec); err != nil {
				return err
			}
		}
		p = dataEnd
	}
	return nil
}

func seiRecord(s *source, r io.ReaderAt, nalStart, dataStart, dataEnd, payloadSize int64, seq *int64) (model.Record, error) {
	if payloadSize < seiPayloadLen {
		return model.Record{}, failOffset(s, model.CodeMalformedRecord, dataStart,
			"user_data_unregistered payload too short")
	}
	buf, err := readAtExact(s, r, dataStart, seiPayloadLen, model.CodeOffsetOutOfBounds, "SEI payload")
	if err != nil {
		return model.Record{}, err
	}
	ms := int64(binary.BigEndian.Uint32(buf[seiUUIDLen:]))
	*seq++
	return model.Record{
		TrackID:      s.trackID,
		Kind:         model.KindSEI,
		Seq:          *seq,
		SourceOffset: nalStart,
		SourceEnd:    dataEnd,
		SourceNs:     ms * 1_000_000,
		Summary:      "sei user_data_unregistered",
	}, nil
}

// readSEIInt decodes the ff-extended integer form used by SEI headers.
func readSEIInt(r io.ReaderAt, off, limit int64) (uint64, int, error) {
	var v uint64
	for i := int64(0); ; i++ {
		if off+i >= limit {
			return 0, 0, io.ErrUnexpectedEOF
		}
		b, err := readByteAt(r, off+i)
		if err != nil {
			return 0, 0, err
		}
		v += uint64(b)
		if b != 0xff {
			return v, int(i + 1), nil
		}
		if i > 8 {
			return 0, 0, io.ErrUnexpectedEOF
		}
	}
}

func readByteAt(r io.ReaderAt, off int64) (byte, error) {
	var b [1]byte
	if _, err := r.ReadAt(b[:], off); err != nil {
		return 0, err
	}
	return b[0], nil
}

func mustByte(r io.ReaderAt, off int64) byte {
	b, err := readByteAt(r, off)
	if err != nil {
		return 0xff
	}
	return b
}

// findStartCode locates the next 00 00 01 prefix at or after from. It returns
// the offset of the first zero and the prefix length (3 or 4).
func findStartCode(r io.ReaderAt, from, size int64) (int64, int, bool, error) {
	const chunk = 64 * 1024
	buf := make([]byte, chunk+2)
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
		pos += n
	}
	return 0, 0, false, nil
}
