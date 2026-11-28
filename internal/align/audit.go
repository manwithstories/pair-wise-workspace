package align

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"archivist/internal/clock"
)

// auditSegment is one row of the auditable fragment list.
type auditSegment struct {
	Representation string   `json:"representation"`
	Index          int      `json:"index"`
	StartTicks     int64    `json:"start_ticks"`
	EndTicks       int64    `json:"end_ticks"`
	DurationTicks  int64    `json:"duration_ticks"`
	URI            string   `json:"uri"`
	SubtitleEvents []string `json:"subtitle_event_keys,omitempty"`
	MetadataEvents []string `json:"metadata_event_keys,omitempty"`
	SHA256         string   `json:"sha256"`
}

type auditDocument struct {
	Version          int            `json:"version"`
	SourceDigest     string         `json:"source_digest"`
	Timescale        int64          `json:"timescale"`
	SegmentCount     int            `json:"segment_count"`
	SubtitleSegments int            `json:"subtitle_segments"`
	Representations  int            `json:"representations"`
	Segments         []auditSegment `json:"segments"`
}

func writeAudit(spec ManifestSpec, res *ManifestResult) error {
	subBySeg := map[int][]string{}
	for _, a := range spec.SubtitleEvents {
		subBySeg[a.Segment] = append(subBySeg[a.Segment], a.Event.Key)
	}
	metaBySeg := map[int][]string{}
	for _, a := range spec.Metadata {
		metaBySeg[a.Segment] = append(metaBySeg[a.Segment], a.Event.Key)
	}
	doc := auditDocument{
		Version:          1,
		SourceDigest:     spec.SourceDigest,
		Timescale:        clock.Timescale,
		SegmentCount:     res.SegmentCount,
		SubtitleSegments: res.SubtitleSegs,
		Representations:  len(spec.Representations),
	}
	for _, rep := range spec.Representations {
		for _, seg := range spec.Segments {
			row := auditSegment{
				Representation: rep.ID,
				Index:          seg.Index,
				StartTicks:     int64(seg.Start),
				EndTicks:       int64(seg.End),
				DurationTicks:  int64(seg.Duration()),
				URI:            segmentURI(rep.ID, seg.Index),
				SubtitleEvents: normalizeKeys(subBySeg[seg.Index]),
				MetadataEvents: normalizeKeys(metaBySeg[seg.Index]),
			}
			sum := sha256.Sum256([]byte(row.Representation + "|" + strconv.Itoa(row.Index) + "|" +
				strconv.FormatInt(row.StartTicks, 10) + "|" + strconv.FormatInt(row.EndTicks, 10) + "|" +
				row.URI + "|" + joinKeys(row.SubtitleEvents) + "|" + joinKeys(row.MetadataEvents)))
			row.SHA256 = hex.EncodeToString(sum[:])
			doc.Segments = append(doc.Segments, row)
		}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFile(filepath.Join(spec.OutputDir, AuditFile), data)
}

func normalizeKeys(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	out := append([]string(nil), keys...)
	// Sort by the temporal suffix so the audit reads in timeline order, then
	// by key for a total deterministic order.
	sort.Slice(out, func(i, j int) bool {
		si, ei := keyRange(out[i])
		sj, ej := keyRange(out[j])
		if si != sj {
			return si < sj
		}
		if ei != ej {
			return ei < ej
		}
		return out[i] < out[j]
	})
	return out
}

// keyRange extracts the "start-end" suffix of an index key.
func keyRange(key string) (int64, int64) {
	bar := strings.LastIndexByte(key, '|')
	if bar < 0 {
		return 0, 0
	}
	rest := key[bar+1:]
	dash := strings.IndexByte(rest, '-')
	if dash < 0 {
		return 0, 0
	}
	start, err1 := strconv.ParseInt(rest[:dash], 10, 64)
	end, err2 := strconv.ParseInt(rest[dash+1:], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0
	}
	return start, end
}

func joinKeys(keys []string) string {
	out := ""
	for i, k := range keys {
		if i > 0 {
			out += "\x1f"
		}
		out += k
	}
	return out
}
