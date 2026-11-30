package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	"pairflow/internal/index"
	"pairflow/internal/model"
)

// ReportEntry is one line of the manifest-ordered merged report.
type ReportEntry struct {
	Index          int    `json:"index"`
	URI            string `json:"uri"`
	State          string `json:"state"`
	Sha256         string `json:"sha256,omitempty"`
	TimelineStartMs int64 `json:"timeline_start_ms"`
	MeasuredMs     int64  `json:"measured_ms,omitempty"`
	KeyframeCount  int    `json:"keyframe_count,omitempty"`
	P95GapMs       int64  `json:"p95_gap_ms,omitempty"`
	IssueClasses   []string `json:"issue_classes,omitempty"`
}

// MergedReport is the complete deterministic execution report.
type MergedReport struct {
	SchemaVersion int           `json:"schema_version"`
	Segments      int           `json:"segments"`
	DoneSegments  int           `json:"done_segments"`
	BadSegments   int           `json:"bad_segments"`
	Entries       []ReportEntry `json:"entries"`
}

// writeMergedReport serializes segment results in manifest order. Because the
// index itself is ordered, concurrent execution cannot reorder this output.
func writeMergedReport(outDir string, idx *index.Index) (string, error) {
	report := MergedReport{
		SchemaVersion: idx.SchemaVersion,
		Segments:      len(idx.Segments),
		Entries:       make([]ReportEntry, 0, len(idx.Segments)),
	}
	for i := range idx.Segments {
		rec := &idx.Segments[i]
		entry := ReportEntry{
			Index:           rec.Index,
			URI:             rec.URI,
			State:           string(rec.State),
			Sha256:          rec.Sha256,
			TimelineStartMs: rec.TimelineStartMs,
			MeasuredMs:      rec.MeasuredMillis,
			KeyframeCount:   rec.KeyframeCount,
			P95GapMs:        rec.P95GapMillis,
		}
		seen := map[string]bool{}
		for _, is := range rec.Issues {
			if !seen[string(is.Class)] {
				entry.IssueClasses = append(entry.IssueClasses, string(is.Class))
				seen[string(is.Class)] = true
			}
		}
		sort.Strings(entry.IssueClasses)
		if rec.State == model.StateDone {
			report.DoneSegments++
		}
		if len(rec.Issues) > 0 {
			report.BadSegments++
		}
		report.Entries = append(report.Entries, entry)
	}
	path := filepath.Join(outDir, "report.json")
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}
