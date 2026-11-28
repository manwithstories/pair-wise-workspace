package index

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// writeEntries atomically persists the sparse page directory.
func writeEntries(dir string, meta []PageMeta) error {
	var b bytes.Buffer
	b.WriteString("MFE1")
	var n [8]byte
	binary.BigEndian.PutUint32(n[:4], uint32(len(meta)))
	b.Write(n[:4])
	for _, pm := range meta {
		binary.BigEndian.PutUint64(n[:], uint64(pm.FirstTime))
		b.Write(n[:8])
		binary.BigEndian.PutUint64(n[:], uint64(pm.LastTime))
		b.Write(n[:8])
		binary.BigEndian.PutUint64(n[:], uint64(pm.Bytes))
		b.Write(n[:8])
		binary.BigEndian.PutUint32(n[:4], uint32(pm.Count))
		b.Write(n[:4])
	}
	tmp := filepath.Join(dir, EntriesName+".tmp")
	if err := os.WriteFile(tmp, b.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, EntriesName))
}

// ReadEntries loads the sparse page directory.
func ReadEntries(dir string) ([]PageMeta, error) {
	data, err := os.ReadFile(filepath.Join(dir, EntriesName))
	if err != nil {
		return nil, err
	}
	if len(data) < 8 || string(data[:4]) != "MFE1" {
		return nil, errors.New("entries: bad magic")
	}
	count := int(binary.BigEndian.Uint32(data[4:8]))
	need := 8 + count*28
	if len(data) != need {
		return nil, fmt.Errorf("entries: length %d want %d", len(data), need)
	}
	out := make([]PageMeta, count)
	p := 8
	for i := range out {
		out[i].Index = i
		out[i].FirstTime = int64(binary.BigEndian.Uint64(data[p:]))
		out[i].LastTime = int64(binary.BigEndian.Uint64(data[p+8:]))
		out[i].Bytes = int64(binary.BigEndian.Uint64(data[p+16:]))
		out[i].Count = int(binary.BigEndian.Uint32(data[p+24:]))
		p += 28
	}
	return out, nil
}
