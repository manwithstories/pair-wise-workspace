package media

import (
	"image"
	"image/png"
	"io"
	"path/filepath"
)

// writePNG is a package seam so tests can force encoder failures.
var writePNG = func(w io.Writer, img image.Image) error { return png.Encode(w, img) }

// joinRoot is a seam over filepath.Join for path-traversal tests.
var joinRoot = func(root, rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
