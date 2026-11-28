// Package manifest parses HLS and DASH playlists into one normalized model.
// Every segment carries an integer nanosecond start and duration; the raw
// decimal/ticks representation is converted once, at the edge.
package manifest

import (
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"relayforge/internal/timebase"
)

// Kind identifies the source format of a rendition.
type Kind string

const (
	KindHLS  Kind = "hls"
	KindDASH Kind = "dash"
)

// Track names used throughout the pipeline.
const (
	TrackVideo = "video"
	TrackAudio = "audio"
)

// Segment is one media segment reference on the shared nanosecond timeline.
// URI is slash-separated and relative to the bundle root.
type Segment struct {
	Number    int64             `json:"number"`
	Start     timebase.Instant  `json:"start_ns"`
	Duration  timebase.Duration `json:"duration_ns"`
	URI       string            `json:"uri"`
	Byterange *Byterange        `json:"byterange,omitempty"`
	// Missing marks a slot whose media reference was quarantined (duplicate
	// or repeated). The slot keeps its Start and Duration so later slots are
	// never compressed; alignment turns it into an empty slot.
	Missing bool `json:"missing,omitempty"`
}

// End returns the exclusive end instant of the segment.
func (s Segment) End() timebase.Instant { return s.Start + timebase.Instant(s.Duration) }

// Byterange is an optional sub-range within URI (HLS EXT-X-BYTERANGE).
type Byterange struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

// Rendition is a single quality level or audio track normalized from either
// format. Segments are ordered by start time and must not overlap.
type Rendition struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Track      string    `json:"track"`
	Codecs     string    `json:"codecs,omitempty"`
	Bandwidth  int64     `json:"bandwidth,omitempty"`
	Resolution string    `json:"resolution,omitempty"`
	Language   string    `json:"language,omitempty"`
	Kind       Kind      `json:"kind"`
	Source     string    `json:"source"`
	Segments   []Segment `json:"segments"`
}

// End is the exclusive end of the last segment (zero for an empty rendition).
func (r Rendition) End() timebase.Instant {
	if len(r.Segments) == 0 {
		return 0
	}
	return r.Segments[len(r.Segments)-1].End()
}

// Duration is the covered span of the rendition.
func (r Rendition) Duration() timebase.Duration {
	if len(r.Segments) == 0 {
		return 0
	}
	return timebase.Duration(r.End() - r.Segments[0].Start)
}

// Limits bounds every parser allocation. Nothing in the pipeline may exceed
// these, so a hostile or broken manifest cannot exhaust memory.
type Limits struct {
	ManifestBytes int64
	Segments      int
	Renditions    int
}

// DefaultLimits are used by the CLI when no override is supplied.
func DefaultLimits() Limits {
	return Limits{ManifestBytes: 4 << 20, Segments: 5000, Renditions: 32}
}

// clamp normalizes zero/negative limits to defaults.
func (l Limits) clamp() Limits {
	d := DefaultLimits()
	if l.ManifestBytes <= 0 {
		l.ManifestBytes = d.ManifestBytes
	}
	if l.Segments <= 0 {
		l.Segments = d.Segments
	}
	if l.Renditions <= 0 {
		l.Renditions = d.Renditions
	}
	return l
}

// SecurePath resolves ref relative to the directory of baseRel, keeping the
// result inside root. Absolute paths, parent escapes and symlink escapes are
// rejected: relay inputs are local but must never reach outside the bundle.
// It returns the slash-separated bundle-relative path and the absolute path.
func SecurePath(root, baseRel, ref string) (string, string, error) {
	joined, err := LexicalRel(baseRel, ref)
	if err != nil {
		return "", "", err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", "", timebase.Wrap(err, timebase.StageInput, "root-invalid", "resolve root")
	}
	abs := filepath.Join(rootAbs, filepath.FromSlash(joined))
	if rel, err := filepath.Rel(rootAbs, abs); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", timebase.New(timebase.StageParse, "path-escape", "path %q escapes the bundle root", ref)
	}
	// If the target exists, make sure no symlink along the way points outside.
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		rootReal, rerr := filepath.EvalSymlinks(rootAbs)
		if rerr == nil {
			if rel, err := filepath.Rel(rootReal, resolved); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return "", "", timebase.New(timebase.StageParse, "path-escape", "path %q resolves outside the bundle root", ref)
			}
		}
	}
	return joined, abs, nil
}

// LexicalRel validates ref against baseRel without touching the filesystem.
// It is used for segment URIs, which are recorded rather than opened during
// parsing but must still be confined to the bundle.
func LexicalRel(baseRel, ref string) (string, error) {
	if ref == "" {
		return "", timebase.New(timebase.StageParse, "path-empty", "empty local path")
	}
	if strings.ContainsRune(ref, 0) {
		return "", timebase.New(timebase.StageParse, "path-invalid", "path %q contains NUL", ref)
	}
	slashRef := filepath.ToSlash(ref)
	if filepath.IsAbs(ref) || strings.HasPrefix(slashRef, "/") || strings.HasPrefix(ref, `\`) {
		return "", timebase.New(timebase.StageParse, "path-escape", "absolute path %q is not allowed", ref)
	}
	baseDir := path.Dir(filepath.ToSlash(baseRel))
	joined := path.Clean(path.Join(baseDir, slashRef))
	if joined == ".." || strings.HasPrefix(joined, "../") || joined == "." {
		return "", timebase.New(timebase.StageParse, "path-escape", "path %q escapes the bundle root", ref)
	}
	return joined, nil
}

// readBounded reads a local file, refusing anything above max bytes.
func readBounded(abs string, max int64) ([]byte, error) {
	f, err := os.Open(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, timebase.Wrap(err, timebase.StageInput, "file-missing", "manifest not found: %s", abs)
		}
		return nil, timebase.Wrap(err, timebase.StageInput, "file-open", "open manifest")
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > max {
		return nil, timebase.New(timebase.StageInput, "file-too-large", "manifest is %d bytes, limit %d", st.Size(), max)
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, timebase.Wrap(err, timebase.StageInput, "file-read", "read manifest")
	}
	if int64(len(data)) > max {
		return nil, timebase.New(timebase.StageInput, "file-too-large", "manifest exceeds %d bytes", max)
	}
	return data, nil
}
