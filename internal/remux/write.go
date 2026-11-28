// Package remux writes the validated, recovered bundle into a deterministic
// ZIP container without re-encoding: master image payloads and audio blocks
// are copied byte-for-byte, proxy payloads are passed as produced.
package remux

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"sort"
	"strings"
	"time"

	"archivist/internal/demux"
	"archivist/internal/fanin"
	"archivist/internal/model"
)

// fixedModTime makes output archives byte-deterministic across runs.
var fixedModTime = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// WrittenEntry is one emitted file and its content hash.
type WrittenEntry struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	Hash string `json:"sha256"`
	Size int64  `json:"size"`
}

// Output is the remux evidence returned to the metrics stage.
type Output struct {
	Archive []byte
	Entries []WrittenEntry
}

// Write serializes frames and audio blocks of one fan-in-checked bundle.
// Callers must only invoke this after fanin.Check succeeded.
func Write(b *demux.Bundle, rep *fanin.Report) (*Output, error) {
	if rep == nil {
		return nil, model.New(model.CodeBoundary, "remux requires a boundary report")
	}
	var entries []WrittenEntry
	payloads := map[string][]byte{}
	for _, r := range b.Records {
		switch r.Kind {
		case demux.KindFrame, demux.KindAudio:
		default:
			continue
		}
		p := outputPath(r)
		if _, dup := payloads[p]; dup {
			return nil, model.WithField(model.New(model.CodeDuplicateID,
				"two records map to one output path"), "path", p)
		}
		sum := sha256.Sum256(r.Payload)
		payloads[p] = r.Payload
		kind := "frame"
		if r.Kind == demux.KindAudio {
			kind = "audio"
		}
		entries = append(entries, WrittenEntry{
			Path: p, Kind: kind, Hash: hex.EncodeToString(sum[:]), Size: int64(len(r.Payload)),
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		if err := writeZip(zw, e.Path, payloads[e.Path]); err != nil {
			return nil, err
		}
	}
	manifestJSON := remuxManifest(entries, rep)
	if err := writeZip(zw, "remux/manifest.json", manifestJSON); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, model.Wrap(model.CodeIllegalRecord, "remux archive close", err)
	}
	return &Output{Archive: buf.Bytes(), Entries: entries}, nil
}

func writeZip(zw *zip.Writer, name string, payload []byte) error {
	hdr := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: fixedModTime}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return model.Wrap(model.CodeIllegalRecord, "zip header: "+name, err)
	}
	if _, err := io.Copy(w, bytes.NewReader(payload)); err != nil {
		return model.Wrap(model.CodeIllegalRecord, "zip payload: "+name, err)
	}
	return nil
}

// outputPath preserves the original extension when known; recovered frames
// without an extension default to PNG, matching the generator's codec.
func outputPath(r *demux.Record) string {
	if r.Kind == demux.KindAudio {
		return "audio/" + r.TrackID + "/" + itoa(r.Seq) + ".bin"
	}
	ext := ".png"
	if i := strings.LastIndexByte(r.Path, '.'); i >= 0 {
		suffix := r.Path[i:]
		if suffix == ".png" || suffix == ".jpg" || suffix == ".jpeg" {
			ext = suffix
		}
	}
	return "frame/" + r.TrackID + "/" + r.Rendition + "/" + itoa(r.Seq) + ext
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var neg bool
	if n < 0 {
		neg, n = true, -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
