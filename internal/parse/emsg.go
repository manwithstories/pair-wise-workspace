package parse

import (
	"fmt"
	"io"

	mp4 "github.com/abema/go-mp4"

	"metaflow/internal/model"
)

// ISO BMFF box scanning constants.
const (
	boxHeaderLen      = 8
	boxLargeHeaderLen = 16
)

// parseEmsg walks top-level ISO BMFF boxes and decodes every emsg box with
// go-mp4. The scanner keeps the absolute box offset and validates the declared
// length before handing the payload to the library, so a corrupted size is
// reported at the box header rather than surfacing as a generic library error.
func parseEmsg(s *source, r io.ReaderAt, emit Emitter) error {
	var seq int64
	for off := int64(0); off < s.size; {
		if s.size-off < boxHeaderLen {
			return failOffset(s, model.CodeTruncatedHeader, off, "ISO BMFF box header truncated")
		}
		hdr, err := readAtExact(s, r, off, boxHeaderLen, model.CodeTruncatedHeader, "box header")
		if err != nil {
			return err
		}
		size := int64(binary32(hdr[0:4]))
		typ := string(hdr[4:8])
		headerLen := int64(boxHeaderLen)
		switch size {
		case 0:
			size = s.size - off // extends to end of input
		case 1:
			if s.size-off < boxLargeHeaderLen {
				return failOffset(s, model.CodeTruncatedHeader, off, "large box header truncated")
			}
			large, err := readAtExact(s, r, off, boxLargeHeaderLen, model.CodeTruncatedHeader, "large box header")
			if err != nil {
				return err
			}
			size = int64(binary64(large[8:16]))
			headerLen = boxLargeHeaderLen
		default:
			if size < boxHeaderLen {
				return failOffset(s, model.CodeInvalidLength, off,
					fmt.Sprintf("box size %d smaller than header", size))
			}
		}
		boxEnd := off + size
		if size < headerLen || boxEnd > s.size || boxEnd < off {
			return failOffset(s, model.CodeInvalidLength, off,
				fmt.Sprintf("box %q length %d overruns input (%d bytes left)", typ, size, s.size-off))
		}
		if typ == "emsg" {
			rec, err := decodeEmsg(s, r, off, headerLen, size, &seq)
			if err != nil {
				return err
			}
			if err := emit(rec); err != nil {
				return err
			}
		}
		off = boxEnd
	}
	return nil
}

// decodeEmsg unmarshals one emsg box via go-mp4 and converts its presentation
// time onto the source nanosecond clock with its own declared timescale.
func decodeEmsg(s *source, r io.ReaderAt, off, headerLen, size int64, seq *int64) (model.Record, error) {
	payloadSize := size - headerLen
	if payloadSize < 1 {
		return model.Record{}, failOffset(s, model.CodeTruncatedHeader, off, "emsg payload empty")
	}
	ver, err := readAtExact(s, r, off+headerLen, 1, model.CodeTruncatedHeader, "emsg version")
	if err != nil {
		return model.Record{}, err
	}
	if ver[0] > 1 {
		return model.Record{}, failOffset(s, model.CodeMalformedRecord, off, "unsupported emsg version")
	}
	payload := io.NewSectionReader(r, off+headerLen, payloadSize)
	box := &mp4.Emsg{}
	if _, err := mp4.Unmarshal(payload, uint64(payloadSize), box, mp4.Context{}); err != nil {
		return model.Record{}, errAt(s.trackID, model.CodeMalformedRecord, off, "decode emsg", err)
	}
	if box.Timescale == 0 {
		return model.Record{}, failOffset(s, model.CodeMalformedRecord, off+headerLen, "emsg timescale is zero")
	}
	ticks := int64(box.PresentationTime)
	if ver[0] == 0 {
		ticks = int64(box.PresentationTimeDelta)
	}
	if ticks < 0 {
		return model.Record{}, failOffset(s, model.CodeMalformedRecord, off, "emsg presentation time negative")
	}
	ns, err := model.TicksToNs(ticks, box.Timescale)
	if err != nil {
		return model.Record{}, errAt(s.trackID, model.CodeNumericOverflow, off, "emsg presentation time", err)
	}
	durNs, err := model.TicksToNs(int64(box.EventDuration), box.Timescale)
	if err != nil {
		return model.Record{}, errAt(s.trackID, model.CodeNumericOverflow, off, "emsg duration", err)
	}
	*seq++
	return model.Record{
		TrackID:      s.trackID,
		Kind:         model.KindEmsg,
		Seq:          *seq,
		SourceOffset: off,
		SourceEnd:    off + size,
		SourceNs:     ns,
		DurationNs:   durNs,
		Summary:      fmt.Sprintf("emsg %s/%s id=%d", box.SchemeIdUri, box.Value, box.Id),
	}, nil
}

func binary32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func binary64(b []byte) uint64 {
	return uint64(binary32(b))<<32 | uint64(binary32(b[4:]))
}
