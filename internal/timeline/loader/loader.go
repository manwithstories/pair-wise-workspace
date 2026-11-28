// Package loader resolves manifest frame references to decoded pixels. It
// keeps the timeline free of direct filesystem access so composition is
// testable with an injected loader.
package loader

import (
	"image"

	"archivecheck/internal/adapter/sequence"
	"archivecheck/internal/media"
)

// MaxEncodedBytes is the per-frame encoded-size ceiling enforced on disk.
const MaxEncodedBytes = sequence.MaxEncodedFrameBytes

// Disk returns a FrameLoader rooted at root.
func Disk(root string) func(media.FrameRef) (image.Image, error) {
	return func(fr media.FrameRef) (image.Image, error) {
		return sequence.LoadFrame(root, fr)
	}
}
