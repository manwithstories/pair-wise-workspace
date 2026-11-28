// Package parse streams each declared input, emitting records with absolute
// byte offsets. Every parser preserves the exact location of the bytes it
// reads so a damaged record can be reported to the byte.
package parse

import (
	"bufio"
	"errors"
	"io"
	"os"

	"metaflow/internal/manifest"
	"metaflow/internal/model"
)

// MaxRecordBytes is the hard per-record ceiling. A record larger than this is
// rejected before it can be buffered whole.
const MaxRecordBytes = 1 << 20

// Emitter receives records in source order. Returning an error stops parsing.
type Emitter func(model.Record) error

// source is the immutable context shared by the format parsers.
type source struct {
	trackID   int
	timescale uint32
	size      int64
}

// ParseTrack opens path and streams the track's records through emit.
func ParseTrack(t manifest.Track, path string, emit Emitter) error {
	f, err := os.Open(path)
	if err != nil {
		return errAt(t.TrackID, model.CodeInputIO, 0, "open input", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return errAt(t.TrackID, model.CodeInputIO, 0, "stat input", err)
	}
	s := &source{trackID: t.TrackID, timescale: t.Timescale, size: st.Size()}
	switch t.Type {
	case manifest.TypeWebVTT:
		return parseWebVTT(s, bufio.NewReaderSize(f, 64*1024), emit)
	case manifest.TypeChapters:
		return parseChapters(s, bufio.NewReaderSize(f, 64*1024), emit)
	case manifest.TypeID3:
		return parseID3(s, f, emit)
	case manifest.TypeEmsg:
		return parseEmsg(s, f, emit)
	case manifest.TypeSEI:
		return parseSEI(s, f, emit)
	default:
		return errAt(s.trackID, model.CodeInvalidManifest, 0, "unsupported input type", nil)
	}
}

// errAt builds a parse-stage MediaError pinned to an absolute byte offset.
func errAt(trackID int, code model.Code, off int64, msg string, cause error) *model.MediaError {
	return model.WrapError(trackID, model.StageParse, code, msg, cause).WithOffset(off)
}

// errEOF is the sentinel returned by lineReader.Next at end of input.
var errEOF = errors.New("end of input")

// failOffset reports an offset that points past the end of the source.
func failOffset(s *source, code model.Code, off int64, msg string) *model.MediaError {
	return errAt(s.trackID, code, off, msg, nil)
}

// lineReader yields newline-delimited records while tracking the absolute
// offset of every line and enforcing the per-record size ceiling.
type lineReader struct {
	br      *bufio.Reader
	off     int64
	max     int
	trackID int
	done    bool
}

func newLineReader(s *source, br *bufio.Reader) *lineReader {
	return &lineReader{br: br, max: MaxRecordBytes, trackID: s.trackID}
}

// Next returns the next line without its terminator, its start offset, and
// whether it was terminated by a newline. It returns io.EOF after the last
// line.
func (lr *lineReader) Next() (line []byte, start int64, terminated bool, err error) {
	if lr.done {
		return nil, lr.off, false, errEOF
	}
	start = lr.off
	var buf []byte
	for {
		chunk, e := lr.br.ReadSlice('\n')
		buf = append(buf, chunk...)
		lr.off += int64(len(chunk))
		if len(buf) > lr.max+1 {
			return nil, start, false, errAt(lr.trackID, model.CodeRecordTooLarge, start,
				"line exceeds record ceiling", nil)
		}
		if e == nil {
			terminated = true
			buf = buf[:len(buf)-1]
			break
		}
		if errors.Is(e, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(e, io.EOF) {
			lr.done = true
			if len(buf) == 0 {
				return nil, start, false, errEOF
			}
			break
		}
		return nil, start, false, errAt(lr.trackID, model.CodeInputIO, start, "read line", e)
	}
	if n := len(buf); n > 0 && buf[n-1] == '\r' {
		buf = buf[:n-1]
	}
	return buf, start, terminated, nil
}

// readAtExact reads n bytes at off and maps short reads to precise errors.
func readAtExact(s *source, r io.ReaderAt, off, n int64, code model.Code, what string) ([]byte, error) {
	if off < 0 || n < 0 || off > s.size {
		return nil, failOffset(s, model.CodeOffsetOutOfBounds, off, what+" beyond end of input")
	}
	if n > s.size-off {
		return nil, errAt(s.trackID, code, off, what+" truncated at end of input", nil)
	}
	buf := make([]byte, n)
	if _, err := r.ReadAt(buf, off); err != nil {
		return nil, errAt(s.trackID, model.CodeInputIO, off, "read "+what, err)
	}
	return buf, nil
}
