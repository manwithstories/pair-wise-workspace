package manifest

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/Eyevinn/hls-m3u8/m3u8"

	"pairflow/internal/model"
)

// ParseHLS parses a local HLS master or media playlist. Missing or escaping
// segment references are returned as issues while scanning continues with the
// remaining entries.
func ParseHLS(path string) (*Manifest, []model.Issue, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, nil, err
	}
	if info.Size() > MaxManifestBytes {
		return nil, nil, ErrTooLarge
	}
	root := filepath.Dir(abs)
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, nil, err
	}
	playlist, listType, err := m3u8.DecodeFrom(bytesReader(data), true)
	if err != nil {
		return nil, nil, err
	}

	m := &Manifest{Kind: "hls", Root: root, Source: abs}
	var issues []model.Issue
	switch listType {
	case m3u8.MASTER:
		issues = parseMaster(m, playlist.(*m3u8.MasterPlaylist), 1, root)
	default:
		media := playlist.(*m3u8.MediaPlaylist)
		issues = append(issues, parseMedia(m, abs, media)...)
	}
	return m, issues, nil
}

func parseMaster(m *Manifest, master *m3u8.MasterPlaylist, depth int, root string) []model.Issue {
	var issues []model.Issue
	for _, variant := range master.Variants {
		if variant == nil {
			continue
		}
		path, err := Resolve(root, m.Source, variant.URI)
		if err != nil {
			issues = append(issues, model.Issue{
				Class:        model.IssuePathEscape,
				Confidence:   model.ConfidenceDirect,
				SegmentIndex: -1,
				PacketOffset: -1,
				PacketIndex:  -1,
				Detail:       variant.URI + ": " + err.Error(),
				Source:       "manifest.hls",
			})
			continue
		}
		if depth > MaxManifestDepth {
			issues = append(issues, model.Issue{
				Class:        model.IssueManifestUnreadable,
				Confidence:   model.ConfidenceDirect,
				SegmentIndex: -1,
				PacketOffset: -1,
				PacketIndex:  -1,
				Detail:       "manifest nesting exceeds depth limit at " + variant.URI,
				Source:       "manifest.hls",
			})
			continue
		}
		sub, subIssues, err := parseHLSAt(path, root)
		issues = append(issues, subIssues...)
		if err != nil {
			issues = append(issues, model.Issue{
				Class:        model.IssueManifestUnreadable,
				Confidence:   model.ConfidenceDirect,
				SegmentIndex: -1,
				PacketOffset: -1,
				PacketIndex:  -1,
				Detail:       variant.URI + ": " + err.Error(),
				Source:       "manifest.hls",
			})
			continue
		}
		// Flatten the first variant's segments into a single linear timeline.
		m.Segments = append(m.Segments, sub.Segments...)
		if m.TargetDurationSeconds == 0 {
			m.TargetDurationSeconds = sub.TargetDurationSeconds
		}
	}
	return issues
}

// parseHLSAt reads a nested playlist while keeping the top-level root as the
// confinement boundary for every reference inside it.
func parseHLSAt(abs, root string) (*Manifest, []model.Issue, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return nil, nil, err
	}
	if info.Size() > MaxManifestBytes {
		return nil, nil, ErrTooLarge
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, nil, err
	}
	playlist, _, err := m3u8.DecodeFrom(bytesReader(data), true)
	if err != nil {
		return nil, nil, err
	}
	m := &Manifest{Kind: "hls", Root: root, Source: abs}
	media, ok := playlist.(*m3u8.MediaPlaylist)
	if !ok {
		return m, nil, errors.New("nested master playlists are not supported")
	}
	return m, parseMedia(m, abs, media), nil
}

func parseMedia(m *Manifest, playlistPath string, media *m3u8.MediaPlaylist) []model.Issue {
	var issues []model.Issue
	m.TargetDurationSeconds = float64(media.TargetDuration)
	initURI, initPath := currentMap(media.Map, m.Root, playlistPath, &issues, -1)
	for idx, seg := range media.Segments {
		if seg == nil {
			continue
		}
		if seg.Map != nil {
			initURI, initPath = currentMap(seg.Map, m.Root, playlistPath, &issues, idx)
		}
		entry := &Segment{
			Index:           len(m.Segments),
			URI:             seg.URI,
			Sequence:        int64(seg.SeqId),
			DurationSeconds: seg.Duration,
			InitURI:         initURI,
			InitPath:        initPath,
			Discontinuity:   seg.Discontinuity,
			SizeBytes:       -1,
		}
		abs, err := Resolve(m.Root, playlistPath, seg.URI)
		if err != nil {
			issues = append(issues, model.Issue{
				Class:        model.IssuePathEscape,
				Confidence:   model.ConfidenceDirect,
				SegmentURI:   seg.URI,
				SegmentIndex: entry.Index,
				PacketOffset: -1,
				PacketIndex:  -1,
				Detail:       err.Error(),
				Source:       "manifest.hls",
			})
		} else {
			entry.AbsPath = abs
			exists, size, statErr := StatFile(abs)
			entry.Exists, entry.SizeBytes = exists, size
			if statErr != nil && errors.Is(statErr, ErrTooLarge) {
				issues = append(issues, sizeIssue(seg.URI, entry.Index, statErr))
			} else if !exists {
				issues = append(issues, missingIssue(seg.URI, entry.Index))
			}
		}
		m.Segments = append(m.Segments, entry)
	}
	return issues
}

func currentMap(mp *m3u8.Map, root, base string, issues *[]model.Issue, idx int) (string, string) {
	if mp == nil || mp.URI == "" {
		return "", ""
	}
	path, err := Resolve(root, base, mp.URI)
	if err != nil {
		*issues = append(*issues, model.Issue{
			Class:        model.IssuePathEscape,
			Confidence:   model.ConfidenceDirect,
			SegmentURI:   mp.URI,
			SegmentIndex: idx,
			PacketOffset: -1,
			PacketIndex:  -1,
			Detail:       "init section: " + err.Error(),
			Source:       "manifest.hls",
		})
		return mp.URI, ""
	}
	return mp.URI, path
}

func missingIssue(uri string, idx int) model.Issue {
	return model.Issue{
		Class:        model.IssueMissingSegment,
		Confidence:   model.ConfidenceDirect,
		SegmentURI:   uri,
		SegmentIndex: idx,
		PacketOffset: -1,
		PacketIndex:  -1,
		Detail:       "referenced segment does not exist",
		Source:       "manifest",
	}
}

func sizeIssue(uri string, idx int, err error) model.Issue {
	return model.Issue{
		Class:        model.IssueManifestUnreadable,
		Confidence:   model.ConfidenceDirect,
		SegmentURI:   uri,
		SegmentIndex: idx,
		PacketOffset: -1,
		PacketIndex:  -1,
		Detail:       err.Error(),
		Source:       "manifest",
	}
}
