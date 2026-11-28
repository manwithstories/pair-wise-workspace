// Package manifest writes the delivery manifest and re-checks it against a
// re-parse of the packaged output. Writes are atomic; a manifest only
// exists once the output it describes is complete.
package manifest

import (
	"encoding/json"
	"fmt"
	"os"

	"bcast/internal/fault"
)

// Track describes one packaged elementary stream.
type Track struct {
	ID         int    `json:"id"`
	Kind       string `json:"kind"` // "video" or "audio"
	Codec      string `json:"codec"`
	TimeBase   string `json:"time_base"`
	StartUs    int64  `json:"start_us"`
	DurationUs int64  `json:"duration_us"`
	Samples    int64  `json:"samples,omitempty"`
}

// Manifest is the machine-readable delivery record.
type Manifest struct {
	Version        int     `json:"version"`
	ContentKey     string  `json:"content_key"`
	Tracks         []Track `json:"tracks"`
	DurationUs     int64   `json:"duration_us"`
	AudioSamples   int64   `json:"audio_samples"`
	TargetKbps     int     `json:"target_kbps"`
	ActualKbps     float64 `json:"actual_kbps"`
	LUFSI          float64 `json:"lufs_i"`
	TruePeakDBTP   float64 `json:"true_peak_dbtp"`
	ClippedSamples int64   `json:"clipped_samples"`
	SHA256         string  `json:"sha256"`
}

// Write persists m atomically (temp file + rename).
func Write(path string, m *Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fault.Wrap(fault.KindIO, "manifest", err, "encode")
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fault.Wrap(fault.KindIO, "manifest", err, "write")
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fault.Wrap(fault.KindIO, "manifest", err, "rename")
	}
	return nil
}

// Load reads a manifest.
func Load(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.Wrap(fault.KindIO, "manifest", err, "read")
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "manifest", err, "parse")
	}
	return &m, nil
}

// Compare checks a re-parsed manifest against the written one and returns
// the maximum absolute per-track timing error in microseconds plus a list
// of human-readable mismatches.
func Compare(want, got *Manifest) (maxErrUs int64, mismatches []string) {
	if len(want.Tracks) != len(got.Tracks) {
		mismatches = append(mismatches,
			fmt.Sprintf("track count %d != %d", len(got.Tracks), len(want.Tracks)))
	}
	for _, wt := range want.Tracks {
		var gt *Track
		for i := range got.Tracks {
			if got.Tracks[i].ID == wt.ID && got.Tracks[i].Kind == wt.Kind {
				gt = &got.Tracks[i]
				break
			}
		}
		if gt == nil {
			mismatches = append(mismatches, fmt.Sprintf("track %d/%s missing in reparse", wt.ID, wt.Kind))
			continue
		}
		if gt.Codec != wt.Codec {
			mismatches = append(mismatches,
				fmt.Sprintf("track %d codec %q != %q", wt.ID, gt.Codec, wt.Codec))
		}
		if d := abs64(gt.DurationUs - wt.DurationUs); d > maxErrUs {
			maxErrUs = d
		}
		if d := abs64(gt.StartUs - wt.StartUs); d > maxErrUs {
			maxErrUs = d
		}
	}
	if d := abs64(got.DurationUs - want.DurationUs); d > maxErrUs {
		maxErrUs = d
	}
	return maxErrUs, mismatches
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
