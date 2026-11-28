package sequence

import (
	"path/filepath"
)

var join = func(root, rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
