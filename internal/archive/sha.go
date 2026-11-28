package archive

import (
	"crypto/sha256"
	"hash"
	"io"
)

func newSHA256() hash.Hash { return sha256.New() }

func copyTo(dst io.Writer, src io.Reader) (int64, error) { return io.Copy(dst, src) }
