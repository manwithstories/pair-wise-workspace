package archive

import (
	"io"
	"os"
)

func readFileLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, ioFault("open segment", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, ioFault("read segment", path, err)
	}
	return data, nil
}

// OpenSegment reads one committed segment into memory.
func OpenSegment(root string, rec SegmentFile) ([]byte, error) {
	path, err := Resolve(root, rec.Path)
	if err != nil {
		return nil, err
	}
	return readFileLimited(path, rec.Bytes)
}
