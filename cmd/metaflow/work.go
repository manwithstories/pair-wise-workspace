package main

import (
	"fmt"
	"os"
	"path/filepath"

	"metaflow/internal/index"
	"metaflow/internal/provenance"
)

func prepareWork(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Remove artifacts from a previous fresh run; the page store rewrites.
	for _, name := range []string{index.EntriesName, provenance.ChainName} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func inputDigests(m map[int]string) map[string]string {
	out := make(map[string]string, len(m))
	for id, d := range m {
		out[fmt.Sprint(id)] = d
	}
	return out
}

func rejectedIDs(m map[int]error) []int {
	out := make([]int, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	return out
}
