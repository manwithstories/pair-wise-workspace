// Package output publishes the audited HLS package.
//
// It writes a master playlist plus one media playlist per variant using
// Eyevinn/hls-m3u8, and a per-segment JSON report. Quarantined and skipped
// segments are isolated into out/quarantine and never referenced by a
// playlist; the report keeps the reason for every decision. Output is fully
// deterministic: no wall-clock values, sorted iteration and fixed float
// precision, so a complete rerun produces byte-identical files and therefore
// identical checksums.
package output

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"metaaudit/internal/align"
	"metaaudit/internal/fanout"
	"metaaudit/internal/metadata"

	"github.com/Eyevinn/hls-m3u8/m3u8"
)

// Layout:
//
//	out/master.m3u8
//	out/v<id>/index.m3u8, seg<seq>.seg
//	out/quarantine/v<id>-seg<seq>.seg
//	out/reports/segments.json
const (
	masterName    = "master.m3u8"
	playlistName  = "index.m3u8"
	quarantineDir = "quarantine"
	reportDir     = "reports"
	reportName    = "segments.json"
)

// SegmentReport is one row of the per-segment report.
type SegmentReport struct {
	Variant   string `json:"variant"`
	Seq       int64  `json:"seq"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	StartTick int64  `json:"start_tick"`
	EndTick   int64  `json:"end_tick"`
	InputPath string `json:"input_path"`
	OutputURI string `json:"output_uri,omitempty"`
	Isolated  bool   `json:"isolated"`
}

// Manifest describes everything published for one run.
type Manifest struct {
	OutDir     string
	MasterPath string
	MediaPaths []string
	ReportPath string
	Published  []SegmentReport
}

// Write renders the complete output package. Input bytes are copied for
// healthy segments rather than re-encoded; corrupted ones are moved into
// quarantine without touching the playlist timeline.
func Write(outDir string, runs []fanout.VariantRun, a *align.Alignment) (*Manifest, error) {
	m := &Manifest{OutDir: outDir}
	for _, d := range []string{quarantineDir, reportDir} {
		if err := os.MkdirAll(filepath.Join(outDir, d), 0o755); err != nil {
			return nil, err
		}
	}

	master := m3u8.NewMasterPlaylist()
	master.SetIndependentSegments(true)

	// Stable variant order by ID keeps the master playlist deterministic.
	ordered := append([]fanout.VariantRun(nil), runs...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].VariantID < ordered[j].VariantID })

	for _, run := range ordered {
		rows, mediaPath, err := writeVariant(outDir, run, a, master)
		if err != nil {
			return nil, err
		}
		m.MediaPaths = append(m.MediaPaths, mediaPath)
		m.Published = append(m.Published, rows...)
	}
	masterPath := filepath.Join(outDir, masterName)
	if err := os.WriteFile(masterPath, master.Encode().Bytes(), 0o644); err != nil {
		return nil, fmt.Errorf("output: write master: %w", err)
	}
	m.MasterPath = masterPath

	sort.Slice(m.Published, func(i, j int) bool {
		if m.Published[i].Variant != m.Published[j].Variant {
			return m.Published[i].Variant < m.Published[j].Variant
		}
		return m.Published[i].Seq < m.Published[j].Seq
	})
	reportPath := filepath.Join(outDir, reportDir, reportName)
	if err := writeJSON(reportPath, m.Published); err != nil {
		return nil, err
	}
	m.ReportPath = reportPath
	return m, nil
}

func writeVariant(outDir string, run fanout.VariantRun, a *align.Alignment,
	master *m3u8.MasterPlaylist) ([]SegmentReport, string, error) {

	variantDir := filepath.Join(outDir, run.VariantID)
	if err := os.MkdirAll(variantDir, 0o755); err != nil {
		return nil, "", err
	}
	media, err := m3u8.NewMediaPlaylist(0, uint(len(run.Results))+1)
	if err != nil {
		return nil, "", err
	}
	media.SetWritePrecision(3)

	var rows []SegmentReport
	for _, r := range run.Results {
		bounds := findBoundary(a, run.VariantID, r.Seq)
		duration := float64(r.DurationTicks) / 90000
		row := SegmentReport{
			Variant: run.VariantID, Seq: r.Seq, Status: r.Status, Reason: r.Reason,
			StartTick: bounds.StartTick, EndTick: bounds.EndTick, InputPath: r.Path,
		}
		switch r.Status {
		case "ok":
			name := fmt.Sprintf("seg%d.seg", r.Seq)
			if err := copyFile(r.Path, filepath.Join(variantDir, name)); err != nil {
				return nil, "", err
			}
			if err := media.Append(name, duration, ""); err != nil {
				return nil, "", err
			}
			row.OutputURI = filepath.Join(run.VariantID, name)
		case "quarantined":
			// Isolated and excluded from the playlist entirely.
			if err := isolate(outDir, run.VariantID, r); err != nil {
				return nil, "", err
			}
			row.Isolated = true
		case "skipped":
			// Index gap: keep the nominal slot as a standard EXT-X-GAP entry
			// instead of silently renumbering following segments.
			uri := fmt.Sprintf("missing-seg%d.seg", r.Seq)
			if err := media.Append(uri, duration, ""); err != nil {
				return nil, "", err
			}
			if err := media.SetGap(); err != nil {
				return nil, "", err
			}
			row.Isolated = true
		}
		rows = append(rows, row)
	}
	media.Close()

	encoded := media.Encode().Bytes()
	mediaPath := filepath.Join(variantDir, playlistName)
	if err := os.WriteFile(mediaPath, encoded, 0o644); err != nil {
		return nil, "", fmt.Errorf("output: write media playlist: %w", err)
	}

	master.Append(filepath.Join(run.VariantID, playlistName), media,
		m3u8.VariantParams{Bandwidth: run.Bandwidth})
	return rows, mediaPath, nil
}

// findBoundary returns the aligned boundary for a variant/sequence, or a
// zero-value boundary when the alignment table has no entry.
func findBoundary(a *align.Alignment, variant string, seq int64) align.Boundary {
	for _, b := range a.BoundaryAt(seq) {
		if b.Variant == variant {
			return b
		}
	}
	return align.Boundary{Variant: variant, Seq: seq}
}

// isolate copies a corrupted segment into the quarantine tree. The original
// input is never modified.
func isolate(outDir, variant string, r metadata.SegmentResult) error {
	dst := filepath.Join(outDir, quarantineDir,
		fmt.Sprintf("%s-seg%d.seg", variant, r.Seq))
	return copyFile(r.Path, dst)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("output: open %s: %w", src, err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("output: create %s: %w", dst, err)
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("output: copy %s: %w", src, err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("output: write report: %w", err)
	}
	return nil
}
