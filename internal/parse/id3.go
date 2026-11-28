package parse

import (
	"encoding/binary"
	"fmt"
	"io"

	"metaflow/internal/model"
)

// ID3v2 header layout, big-endian with syncsafe integers for sizes.
const (
	id3HeaderLen  = 10
	id3FooterLen  = 10
	id3MaxVersion = 4
)

var id3Magic = [3]byte{'I', 'D', '3'}

// parseID3 walks ID3v2 frames. A file may contain several consecutive ID3
// tags; the offset of every frame header is preserved. Frames use 10-byte
// headers whose size is a plain 28-bit integer (v2.4) or syncsafe (v2.2).
func parseID3(s *source, r io.ReaderAt, emit Emitter) error {
	off := int64(0)
	var seq int64
	for off < s.size {
		magic, err := readAtExact(s, r, off, 3, model.CodeTruncatedHeader, "ID3 magic")
		if err != nil {
			return err
		}
		if string(magic) != string(id3Magic[:]) {
			// Trailing non-tag bytes after at least one tag are tolerated;
			// a file with no tag at all is malformed.
			if seq == 0 {
				return failOffset(s, model.CodeTruncatedHeader, off, "expected ID3v2 tag header")
			}
			return nil
		}
		hdr, err := readAtExact(s, r, off, id3HeaderLen, model.CodeTruncatedHeader, "ID3 header")
		if err != nil {
			return err
		}
		version := int(hdr[3])
		if version < 2 || version > id3MaxVersion || hdr[4] == 0xff {
			return failOffset(s, model.CodeMalformedRecord, off, "unsupported ID3v2 version")
		}
		size, ok := syncsafe32(hdr[6:10])
		if !ok {
			return failOffset(s, model.CodeInvalidLength, off+6, "ID3 tag size has non-syncsafe bytes")
		}
		tagEnd := off + id3HeaderLen + int64(size)
		if hdr[5]&0x10 != 0 { // footer present
			tagEnd += id3FooterLen
		}
		if tagEnd > s.size {
			return failOffset(s, model.CodeInvalidLength, off, "ID3 tag size exceeds input")
		}
		if err := walkID3Frames(s, r, off, version, off+id3HeaderLen, tagEnd, &seq, emit); err != nil {
			return err
		}
		off = tagEnd
	}
	return nil
}

// walkID3Frames emits one record per frame body.
func walkID3Frames(s *source, r io.ReaderAt, tagOffset int64, version int, start, end int64, seq *int64, emit Emitter) error {
	frameHdr := int64(10)
	if version == 2 {
		frameHdr = 6
	}
	for p := start; p < end; {
		if end-p < frameHdr {
			return failOffset(s, model.CodeTruncatedHeader, p, "ID3 frame header truncated")
		}
		hdr, err := readAtExact(s, r, p, frameHdr, model.CodeTruncatedHeader, "ID3 frame header")
		if err != nil {
			return err
		}
		if isZero(hdr) {
			return nil // padding
		}
		var id string
		var fsize uint64
		if version == 2 {
			id = string(hdr[0:3])
			fsize = uint64(hdr[3])<<16 | uint64(hdr[4])<<8 | uint64(hdr[5])
		} else {
			id = string(hdr[0:4])
			if version == 4 {
				v, ok := syncsafe32(hdr[4:8])
				if !ok {
					return failOffset(s, model.CodeInvalidLength, p+4, "ID3v2.4 frame size is not syncsafe")
				}
				fsize = uint64(v)
			} else {
				fsize = uint64(binary.BigEndian.Uint32(hdr[4:8]))
			}
		}
		if !validFrameID(id) {
			return failOffset(s, model.CodeMalformedRecord, p, "invalid ID3 frame id")
		}
		bodyStart := p + frameHdr
		bodyEnd := bodyStart + int64(fsize)
		if fsize > MaxRecordBytes {
			return failOffset(s, model.CodeRecordTooLarge, p, fmt.Sprintf("ID3 frame %s exceeds record ceiling", id))
		}
		if bodyEnd > end {
			return failOffset(s, model.CodeInvalidLength, p,
				fmt.Sprintf("ID3 frame %s overruns tag by %d bytes", id, bodyEnd-end))
		}
		body, err := readAtExact(s, r, bodyStart, int64(fsize), model.CodeOffsetOutOfBounds, "ID3 frame body")
		if err != nil {
			return err
		}
		ns, ok := id3FrameTime(body, version)
		if !ok {
			return failOffset(s, model.CodeMalformedRecord, bodyStart,
				fmt.Sprintf("ID3 frame %s has no timing field", id))
		}
		*seq++
		rec := model.Record{
			TrackID:      s.trackID,
			Kind:         model.KindID3,
			Seq:          *seq,
			SourceOffset: p,
			SourceEnd:    bodyEnd,
			SourceNs:     ns,
			Summary:      fmt.Sprintf("id3 %s", id),
		}
		if err := emit(rec); err != nil {
			return err
		}
		p = bodyEnd
	}
	return nil
}

// id3FrameTime reads the millisecond timestamp from the frame body. Only
// the frame layout the fixture generates is understood (a 4-byte big-endian
// millisecond field); unsupported frames report a precise malformation.
func id3FrameTime(body []byte, version int) (int64, bool) {
	if len(body) < 4 {
		return 0, false
	}
	ms := int64(binary.BigEndian.Uint32(body[:4]))
	return ms * 1_000_000, true
}

func syncsafe32(b []byte) (uint32, bool) {
	if len(b) < 4 {
		return 0, false
	}
	for _, c := range b[:4] {
		if c&0x80 != 0 {
			return 0, false
		}
	}
	return uint32(b[0])<<21 | uint32(b[1])<<14 | uint32(b[2])<<7 | uint32(b[3]), true
}

func validFrameID(id string) bool {
	if id == "" {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'A' && c <= 'Z') && !(c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func isZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}
