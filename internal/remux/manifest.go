package remux

import (
	"encoding/json"

	"archivist/internal/fanin"
)

// remuxManifest is the deterministic evidence index inside the output archive.
func remuxManifest(entries []WrittenEntry, rep *fanin.Report) []byte {
	type entryDTO struct {
		Path   string `json:"path"`
		Kind   string `json:"kind"`
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
	}
	doc := struct {
		Version          int        `json:"version"`
		VideoTrack       string     `json:"video_track"`
		AudioTrack       string     `json:"audio_track"`
		Renditions       []string   `json:"renditions"`
		FirstPTS         string     `json:"first_pts"`
		LastEndPTS       string     `json:"last_end_pts"`
		FrameCount       int        `json:"frame_count"`
		AudioBlocks      int        `json:"audio_blocks"`
		SampleSpan       int64      `json:"sample_span"`
		AVSyncMaxMs      float64    `json:"av_sync_max_ms"`
		RecoveredWindows int        `json:"recovered_windows"`
		OpenWindows      []string   `json:"open_windows"`
		Entries          []entryDTO `json:"entries"`
	}{
		Version:          1,
		VideoTrack:       rep.VideoTrack,
		AudioTrack:       rep.AudioTrack,
		Renditions:       rep.Renditions,
		FirstPTS:         rep.FirstPTS.String(),
		LastEndPTS:       rep.LastEndPTS.String(),
		FrameCount:       rep.FrameCount,
		AudioBlocks:      rep.AudioBlocks,
		SampleSpan:       rep.SampleSpan,
		AVSyncMaxMs:      rep.AVSyncMaxMs,
		RecoveredWindows: rep.RecoveredWindows,
		OpenWindows:      rep.OpenWindows,
		Entries:          make([]entryDTO, 0, len(entries)),
	}
	for _, e := range entries {
		doc.Entries = append(doc.Entries, entryDTO{Path: e.Path, Kind: e.Kind, SHA256: e.Hash, Size: e.Size})
	}
	raw, _ := json.MarshalIndent(doc, "", "  ")
	return raw
}
