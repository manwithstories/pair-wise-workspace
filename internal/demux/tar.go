package demux

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"

	"archivist/internal/model"
)

// ReadTAR extracts an in-memory TAR archive with the same guards as ReadZIP.
// A truncated tail marks Bundle.Truncated and keeps the entries already read.
func ReadTAR(data []byte, lim Limits) (*Bundle, error) {
	if int64(len(data)) > lim.MaxArchiveBytes {
		return nil, model.New(model.CodeLimitExceeded, "archive exceeds 2 GiB package cap")
	}
	tr := tar.NewReader(bytes.NewReader(data))
	b := &Bundle{Format: "tar", Records: make([]*Record, 0, 16)}
	var total int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) || isTruncatedTar(err) {
				b.Truncated = true
				break
			}
			return nil, model.Wrap(model.CodeIllegalRecord, "tar header read failed", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue // skip directories, pax headers, links
		}
		cleaned, perr := cleanPath(hdr.Name)
		if perr != nil {
			return nil, perr
		}
		if hdr.Size > lim.MaxRecordBytes {
			return nil, model.WithField(
				model.New(model.CodeLimitExceeded, "record exceeds 32 MiB frame cap"),
				"path", cleaned)
		}
		total += hdr.Size
		if total > lim.MaxArchiveBytes {
			return nil, model.New(model.CodeLimitExceeded, "decompressed total exceeds package cap")
		}
		rec, cerr := classify(cleaned)
		if cerr != nil {
			return nil, cerr
		}
		rec.Size = hdr.Size
		payload, rerr := io.ReadAll(io.LimitReader(tr, lim.MaxRecordBytes+1))
		if rerr != nil {
			if errors.Is(rerr, io.ErrUnexpectedEOF) {
				b.Truncated = true
				rec.Payload = payload
				b.Records = append(b.Records, rec)
				break
			}
			return nil, model.Wrap(model.CodeIllegalRecord, "tar payload read: "+cleaned, rerr)
		}
		if int64(len(payload)) > lim.MaxRecordBytes {
			return nil, model.New(model.CodeLimitExceeded, "record exceeds frame cap: "+cleaned)
		}
		rec.Payload = payload
		b.Records = append(b.Records, rec)
	}
	return b, nil
}

// isTruncatedTar recognizes header-level tar corruption from a cut tail.
func isTruncatedTar(err error) bool {
	msg := err.Error()
	return bytes.Contains([]byte(msg), []byte("tar: invalid tar header")) ||
		bytes.Contains([]byte(msg), []byte("archive/tar: missed writing"))
}
