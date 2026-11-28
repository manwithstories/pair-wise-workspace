// Package demux reads ZIP/TAR media archives and rebuilds their index.
package demux

import (
	"path"
	"strconv"
	"strings"

	"archivist/internal/model"
)

// Kind classifies an archive entry.
type Kind int

const (
	KindUnknown Kind = iota
	KindManifest
	KindFrame
	KindSidecar
	KindAudio
	KindParity
)

// Limits guards extraction against hostile archives.
type Limits struct {
	MaxArchiveBytes int64
	MaxRecordBytes  int64
}

// DefaultLimits: single package 2 GiB, single frame 32 MiB.
func DefaultLimits() Limits {
	return Limits{MaxArchiveBytes: 2 << 30, MaxRecordBytes: 32 << 20}
}

// Record is one extracted archive entry with path-derived coordinates.
type Record struct {
	Path        string
	Kind        Kind
	TrackID     string
	Rendition   string
	Seq         int64
	Window      int64
	PTS         model.Rat
	Duration    model.Rat
	SampleStart int64
	SampleCount int64
	Size        int64
	Hash        string // lowercase hex SHA-256, empty until index/repair fills it
	Payload     []byte
}

// FrameMeta is the manifest entry for an image frame.
type FrameMeta struct {
	TrackID   string    `json:"track_id"`
	Rendition string    `json:"rendition"`
	Seq       int64     `json:"seq"`
	Window    int64     `json:"window"`
	PTS       model.Rat `json:"pts"`
	Duration  model.Rat `json:"duration"`
	Hash      string    `json:"hash"`
	Size      int64     `json:"size"`
}

// AudioMeta is the manifest entry for an audio block.
type AudioMeta struct {
	TrackID     string    `json:"track_id"`
	Seq         int64     `json:"seq"`
	Window      int64     `json:"window"`
	SampleStart int64     `json:"sample_start"`
	SampleCount int64     `json:"sample_count"`
	PTS         model.Rat `json:"pts"`
	Hash        string    `json:"hash"`
	Size        int64     `json:"size"`
}

// ParityMeta is the manifest entry for an XOR parity block.
type ParityMeta struct {
	TrackID   string `json:"track_id"`
	Rendition string `json:"rendition"`
	Window    int64  `json:"window"`
	Hash      string `json:"hash"`
	Size      int64  `json:"size"`
}

// Manifest is the archive index.
type Manifest struct {
	Version int          `json:"version"`
	Frames  []FrameMeta  `json:"frames"`
	Audio   []AudioMeta  `json:"audio"`
	Parity  []ParityMeta `json:"parity"`
}

// Bundle is the raw, index-agnostic extraction result.
type Bundle struct {
	Format    string // "zip" or "tar"
	Truncated bool
	Manifest  *Manifest // nil when the index is absent/unreadable
	Records   []*Record
}

// FrameSidecar carries frame metadata beside the payload for index rebuild.
type FrameSidecar struct {
	TrackID   string    `json:"track_id"`
	Rendition string    `json:"rendition"`
	Seq       int64     `json:"seq"`
	Window    int64     `json:"window"`
	PTS       model.Rat `json:"pts"`
	Duration  model.Rat `json:"duration"`
	Hash      string    `json:"hash"`
}

// AudioSidecar carries audio block metadata for index rebuild.
type AudioSidecar struct {
	TrackID     string    `json:"track_id"`
	Seq         int64     `json:"seq"`
	Window      int64     `json:"window"`
	SampleStart int64     `json:"sample_start"`
	SampleCount int64     `json:"sample_count"`
	PTS         model.Rat `json:"pts"`
	Hash        string    `json:"hash"`
}

// cleanPath rejects path traversal, absolute paths and backslashes.
func cleanPath(p string) (string, error) {
	if p == "" || strings.Contains(p, "\\") || path.IsAbs(p) {
		return "", model.New(model.CodeIllegalRecord, "illegal path: "+p)
	}
	cleaned := path.Clean(p)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", model.New(model.CodePathTraversal, "path escapes root: "+p)
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == ".." {
			return "", model.New(model.CodePathTraversal, "path escapes root: "+p)
		}
	}
	return cleaned, nil
}

// classify derives kind and coordinates from the canonical archive layout.
func classify(p string) (*Record, error) {
	rec := &Record{Path: p}
	parts := strings.Split(p, "/")
	switch {
	case p == "manifest.json":
		rec.Kind = KindManifest
		return rec, nil
	case len(parts) == 4 && parts[0] == "frame":
		// frame/<track>/<rend>/<seq>.<ext>
		seq, err := parseStem(parts[3])
		if err != nil {
			return nil, model.Wrap(model.CodeIllegalRecord, "bad frame path "+p, err)
		}
		rec.Kind, rec.TrackID, rec.Rendition, rec.Seq = KindFrame, parts[1], parts[2], seq
		return rec, nil
	case len(parts) == 4 && parts[0] == "sidecar" && parts[1] == "audio":
		// sidecar/audio/<track>/<seq>.json (must precede the generic sidecar case)
		seq, err := parseStem(parts[3])
		if err != nil || parts[3] != strconv.FormatInt(seq, 10)+".json" {
			return nil, model.Wrap(model.CodeIllegalRecord, "bad audio sidecar path "+p, err)
		}
		rec.Kind, rec.TrackID, rec.Seq = KindSidecar, parts[2], seq
		rec.Rendition = "@audio" // rebuild routing marker, never an archive rendition
		return rec, nil
	case len(parts) == 4 && parts[0] == "sidecar":
		// sidecar/<track>/<rend>/<seq>.json
		seq, err := parseStem(parts[3])
		if err != nil || parts[3] != strconv.FormatInt(seq, 10)+".json" {
			return nil, model.Wrap(model.CodeIllegalRecord, "bad sidecar path "+p, err)
		}
		rec.Kind, rec.TrackID, rec.Rendition, rec.Seq = KindSidecar, parts[1], parts[2], seq
		return rec, nil
	case len(parts) == 3 && parts[0] == "audio":
		// audio/<track>/<seq>.bin (payload) or .json (audio sidecar)
		seq, err := parseStem(parts[2])
		if err != nil {
			return nil, model.Wrap(model.CodeIllegalRecord, "bad audio path "+p, err)
		}
		rec.TrackID, rec.Seq = parts[1], seq
		if strings.HasSuffix(parts[2], ".json") {
			rec.Kind = KindSidecar
		} else {
			rec.Kind = KindAudio
		}
		return rec, nil
	case len(parts) == 4 && parts[0] == "parity":
		// parity/<track>/<rend>/<window>.xor
		win, err := parseStem(parts[3])
		if err != nil {
			return nil, model.Wrap(model.CodeIllegalRecord, "bad parity path "+p, err)
		}
		rec.Kind, rec.TrackID, rec.Rendition, rec.Window = KindParity, parts[1], parts[2], win
		return rec, nil
	default:
		return nil, model.New(model.CodeIllegalRecord, "unrecognized archive path: "+p)
	}
}

func parseStem(name string) (int64, error) {
	stem := name
	if i := strings.IndexByte(name, '.'); i >= 0 {
		stem = name[:i]
	}
	return strconv.ParseInt(stem, 10, 64)
}
