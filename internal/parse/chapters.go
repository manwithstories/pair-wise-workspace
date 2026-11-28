package parse

import (
	"bufio"
	"bytes"
	"encoding/json"

	"metaflow/internal/model"
)

// chapterLine is the on-wire shape of a chapter record.
type chapterLine struct {
	StartTick int64  `json:"start_tick"`
	EndTick   int64  `json:"end_tick"`
	Title     string `json:"title"`
}

// parseChapters streams chapter JSONL. One object per line, at most 1 MiB.
// The source offset is the first byte of the line.
func parseChapters(s *source, br *bufio.Reader, emit Emitter) error {
	lr := newLineReader(s, br)
	var seq int64
	for {
		line, off, _, err := lr.Next()
		if err != nil {
			if err == errEOF {
				return nil
			}
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var ch chapterLine
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&ch); err != nil {
			return errAt(s.trackID, model.CodeMalformedRecord, off, "decode chapter", err)
		}
		if ch.StartTick < 0 || ch.EndTick < ch.StartTick {
			return errAt(s.trackID, model.CodeMalformedRecord, off, "invalid chapter tick range", nil)
		}
		startNs, err := model.TicksToNs(ch.StartTick, s.timescale)
		if err != nil {
			return errAt(s.trackID, model.CodeNumericOverflow, off, "chapter start tick", err)
		}
		endNs, err := model.TicksToNs(ch.EndTick, s.timescale)
		if err != nil {
			return errAt(s.trackID, model.CodeNumericOverflow, off, "chapter end tick", err)
		}
		seq++
		rec := model.Record{
			TrackID:      s.trackID,
			Kind:         model.KindChapter,
			Seq:          seq,
			SourceOffset: off,
			SourceEnd:    off + int64(len(line)),
			SourceNs:     startNs,
			DurationNs:   endNs - startNs,
			Summary:      "chapter " + ch.Title,
		}
		if err := emit(rec); err != nil {
			return err
		}
	}
}
