package archive

import (
	"encoding/json"
	"os"
	"path/filepath"

	"archivecheck/internal/media"
	"archivecheck/internal/timeline"
)

// BundleManifest is the restoration recipe persisted next to the segments.
// verify replays it against the source manifests and recomputes every
// expected frame digest without trusting the segment index for content.
type BundleManifest struct {
	Version       string        `json:"version"`
	Seed          int64         `json:"seed"`
	Width         int           `json:"width"`
	Height        int           `json:"height"`
	FrameRate     int64         `json:"frame_rate"`
	SampleNs      int64         `json:"sample_ns"`
	StartNs       int64         `json:"start_ns"`
	EndNs         int64         `json:"end_ns"`
	FrameTotal    int           `json:"frame_total"`
	SegmentFrames int           `json:"segment_frames"`
	Layers        []BundleLayer `json:"layers"`
}

// BundleLayer records one track's stack position and source manifest path.
type BundleLayer struct {
	Name     string  `json:"name"`
	Layer    int     `json:"layer"`
	Opacity  float64 `json:"opacity"`
	Manifest string  `json:"manifest"`
}

// ManifestPath is the per-bundle recipe filename.
func ManifestPath(root string) string { return filepath.Join(root, "bundle.json") }

// WriteBundleManifest persists the recipe atomically.
func WriteBundleManifest(root string, m BundleManifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return ioFault("marshal bundle manifest", "", err)
	}
	final := ManifestPath(root)
	tmp := final + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return ioFault("write bundle manifest", tmp, err)
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return ioFault("rename bundle manifest", final, err)
	}
	return nil
}

// ReadBundleManifest loads the recipe. A missing file is an invalid bundle.
func ReadBundleManifest(root string) (BundleManifest, error) {
	data, err := os.ReadFile(ManifestPath(root))
	if err != nil {
		if os.IsNotExist(err) {
			return BundleManifest{}, media.NewFault(media.FaultInvalidManifest, media.StageArchive,
				"bundle has no bundle.json").WithSource(root)
		}
		return BundleManifest{}, ioFault("read bundle manifest", root, err)
	}
	var m BundleManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return BundleManifest{}, media.NewFault(media.FaultInvalidManifest, media.StageArchive,
			"bundle.json is not valid JSON").WithSource(root).WithError(err)
	}
	if m.FrameTotal <= 0 || len(m.Layers) == 0 {
		return BundleManifest{}, media.NewFault(media.FaultInvalidManifest, media.StageArchive,
			"bundle.json is incomplete").WithSource(root)
	}
	return m, nil
}

// SpecsFromManifest re-derives the segment plan and sample timeline.
func SpecsFromManifest(m BundleManifest, segmentFrames int) []SegmentSpec {
	var out []SegmentSpec
	timeAt := func(i int) int64 { return m.StartNs + int64(i)*m.SampleNs }
	for start := 0; start < m.FrameTotal; start += segmentFrames {
		end := start + segmentFrames
		if end > m.FrameTotal {
			end = m.FrameTotal
		}
		out = append(out, SegmentSpec{
			ID:         fmtID(len(out)),
			Frames:     end - start,
			FirstIndex: start, LastIndex: end - 1,
			FirstTimeNs: timeAt(start), LastTimeNs: timeAt(end - 1),
		})
	}
	return out
}

// PlanFromManifest rebuilds the minimal plan verify needs for composition.
func PlanFromManifest(m BundleManifest) timeline.Plan {
	return timeline.Plan{
		Width: m.Width, Height: m.Height, FrameRate: m.FrameRate,
		SampleNs: m.SampleNs, StartNs: m.StartNs, EndNs: m.EndNs,
		FrameTotal: m.FrameTotal,
		Timebase:   media.Timebase{TicksPerSecond: m.FrameRate},
	}
}
