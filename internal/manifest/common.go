// Package manifest parses local HLS playlists and DASH MPDs into a common
// Segment descriptor list. All referenced paths are confined to a root
// directory: traversal outside it, including through symlinks, is rejected.
package manifest

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// bytesReader wraps bytes.NewReader so manifest callers stay terse.
func bytesReader(data []byte) *bytes.Reader { return bytes.NewReader(data) }

// Limits enforced while resolving manifests.
const (
	// MaxSegmentBytes rejects referenced media files larger than 64 MiB so
	// that memory use stays bounded regardless of fixture content.
	MaxSegmentBytes int64 = 64 << 20
	// MaxManifestDepth bounds master -> media playlist nesting.
	MaxManifestDepth = 2
	// MaxManifestBytes caps a single manifest file at 4 MiB.
	MaxManifestBytes int64 = 4 << 20
)

// ErrPathEscape means a reference leaves the allowed root.
var ErrPathEscape = errors.New("manifest reference escapes root directory")

// ErrTooLarge means a referenced file exceeds MaxSegmentBytes.
var ErrTooLarge = errors.New("referenced file exceeds size limit")

// Segment is the manifest-neutral description of one media segment.
type Segment struct {
	// Index is the zero-based position on the manifest timeline.
	Index int
	// URI is the URI as written in the manifest.
	URI string
	// AbsPath is the resolved, root-confined local file path.
	AbsPath string
	// Sequence is the manifest sequence number (HLS MEDIA-SEQUENCE based).
	Sequence int64
	// DurationSeconds is the declared duration from the manifest.
	DurationSeconds float64
	// InitURI is the initialization section URI (EXT-X-MAP / MPD Initialization).
	InitURI string
	// InitPath is the resolved local path of the initialization section.
	InitPath string
	// Discontinuity marks an HLS EXT-X-DISCONTINUITY boundary.
	Discontinuity bool
	// Exists records whether the referenced file is present and readable.
	Exists bool
	// SizeBytes is the on-disk size; -1 when the file is missing.
	SizeBytes int64
}

// Manifest is the parsed result shared by HLS and DASH inputs.
type Manifest struct {
	// Kind is "hls" or "dash".
	Kind string
	// Root is the directory used as the confinement root.
	Root string
	// Source is the absolute path of the parsed manifest file.
	Source string
	// Segments is the ordered segment descriptor list.
	Segments []*Segment
	// TargetDurationSeconds is the declared target segment duration.
	TargetDurationSeconds float64
}

// Resolve maps a possibly relative URI against base and confines it to root.
// It rejects absolute http(s) URLs, parent traversal that escapes root and
// symlinks whose target escapes root. The returned path is absolute but the
// file's existence is checked separately.
func Resolve(root, base, uri string) (string, error) {
	if uri == "" {
		return "", errors.New("empty URI")
	}
	if strings.HasPrefix(uri, "http://") || strings.HasPrefix(uri, "https://") {
		return "", errors.New("online resources are not supported: " + uri)
	}
	cleanURI := filepath.Clean(uri)
	if filepath.IsAbs(cleanURI) {
		// Absolute local paths are allowed only when they stay inside root.
	} else {
		cleanURI = filepath.Join(filepath.Dir(base), cleanURI)
	}
	abs, err := filepath.Abs(cleanURI)
	if err != nil {
		return "", err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if !within(abs, rootAbs) {
		return "", ErrPathEscape
	}
	// Reject symlink chains that point outside the root.
	if err := checkSymlinks(abs, rootAbs); err != nil {
		return "", err
	}
	return abs, nil
}

func within(path, root string) bool {
	if path == root {
		return true
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// checkSymlinks walks every component of path and ensures no symlink target
// escapes root. Missing components are tolerated here (a missing file becomes
// a missing-segment issue instead of a path-escape error).
func checkSymlinks(path, root string) error {
	cur := root
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		target, err := os.Readlink(cur)
		if err != nil {
			continue // not a symlink, or does not exist yet
		}
		resolved := target
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(filepath.Dir(cur), resolved)
		}
		resolved, err = filepath.Abs(filepath.Clean(resolved))
		if err != nil {
			return err
		}
		if !within(resolved, root) {
			return ErrPathEscape
		}
	}
	return nil
}

// StatFile fills existence and size information, enforcing the size cap.
func StatFile(path string) (exists bool, size int64, err error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, -1, nil
		}
		return false, -1, err
	}
	if info.Size() > MaxSegmentBytes {
		return true, info.Size(), ErrTooLarge
	}
	return true, info.Size(), nil
}
