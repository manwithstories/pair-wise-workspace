package demux

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"

	"archivist/internal/model"
)

// ReadZIP extracts an in-memory ZIP archive, enforcing limits and path rules.
// Structural truncation sets Bundle.Truncated; entries read before the fault
// are retained so downstream XOR recovery can still act on them.
func ReadZIP(data []byte, lim Limits) (*Bundle, error) {
	if int64(len(data)) > lim.MaxArchiveBytes {
		return nil, model.New(model.CodeLimitExceeded, "archive exceeds 2 GiB package cap")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		if errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, model.Wrap(model.CodeTruncated, "zip central directory unreadable", err)
		}
		return nil, model.Wrap(model.CodeIllegalRecord, "zip open failed", err)
	}
	b := &Bundle{Format: "zip", Records: make([]*Record, 0, len(zr.File))}
	var total int64
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		cleaned, perr := cleanPath(f.Name)
		if perr != nil {
			return nil, perr
		}
		if int64(f.UncompressedSize64) > lim.MaxRecordBytes {
			return nil, model.WithField(
				model.New(model.CodeLimitExceeded, "record exceeds 32 MiB frame cap"),
				"path", cleaned)
		}
		total += int64(f.UncompressedSize64)
		if total > lim.MaxArchiveBytes {
			return nil, model.New(model.CodeLimitExceeded, "decompressed total exceeds package cap")
		}
		rec, cerr := classify(cleaned)
		if cerr != nil {
			return nil, cerr
		}
		rec.Size = int64(f.UncompressedSize64)
		payload, rerr := readZipEntry(f, lim.MaxRecordBytes)
		if rerr != nil {
			if errors.Is(rerr, io.ErrUnexpectedEOF) || errors.Is(rerr, zip.ErrChecksum) {
				b.Truncated = true
				rec.Payload = payload // keep partial bytes; hash check fails downstream
			} else {
				return nil, rerr
			}
		} else {
			rec.Payload = payload
		}
		b.Records = append(b.Records, rec)
	}
	return b, nil
}

func readZipEntry(f *zip.File, maxBytes int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, model.Wrap(model.CodeIllegalRecord, "zip entry open: "+f.Name, err)
	}
	defer rc.Close()
	buf := make([]byte, 0, f.UncompressedSize64)
	w := bytes.NewBuffer(buf)
	n, err := io.Copy(w, io.LimitReader(rc, maxBytes+1))
	if err != nil {
		return w.Bytes(), err
	}
	if n > maxBytes {
		return nil, model.New(model.CodeLimitExceeded, "record exceeds frame cap: "+f.Name)
	}
	return w.Bytes(), nil
}
