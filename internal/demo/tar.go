package demo

import (
	"archive/tar"
	"bytes"
)

// serializeTar packs the sorted entries into an uncompressed in-memory TAR.
func serializeTar(names []string, files map[string][]byte) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, n := range names {
		payload := files[n]
		hdr := &tar.Header{
			Name:     n,
			Mode:     0o644,
			Size:     int64(len(payload)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			panic(err)
		}
		if _, err := tw.Write(payload); err != nil {
			panic(err)
		}
	}
	if err := tw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
