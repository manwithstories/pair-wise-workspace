package ingest

import (
	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/model"
)

// This file holds the shared result and event plumbing for the binary metadata
// parsers: ID3 tags (id3.go), ISO BMFF event messages (emsg.go) and H.264/H.265
// SEI user-data messages (sei.go).
//
// MetaParseResult is the output of a binary timed-metadata parse.
type MetaParseResult struct {
	Events   []model.Event
	Findings []*diag.Error
	Bad      int
	Track    string
	Type     model.EventType
}

// attachFile stamps the source path on retained findings.
func (r *MetaParseResult) attachFile(file string) {
	for _, f := range r.Findings {
		if f.File == "" {
			f.File = file
		}
	}
}

// First returns the first retained finding, if any.
func (r MetaParseResult) First() *diag.Error {
	if len(r.Findings) == 0 {
		return nil
	}
	return r.Findings[0]
}

// Bounds for a single metadata record, enforced before allocation.
const (
	maxMetaRecordBytes = 8 << 20
	maxMetaEvents      = 1 << 18
	maxID3Frames       = 1 << 12
)

func (r *MetaParseResult) record(err *diag.Error) {
	r.Bad++
	if len(r.Findings) < maxRetainedFindings {
		r.Findings = append(r.Findings, err)
	}
}

func newMetaEvent(track, file, digest string, typ model.EventType, rng clock.Range, text, codec string, off int64) model.Event {
	return model.Event{
		Key:          model.NewKey(digest, track, typ, rng),
		SourceDigest: digest,
		Track:        track,
		Type:         typ,
		Range:        rng,
		Text:         text,
		File:         file,
		Offset:       off,
		Codec:        codec,
	}
}
